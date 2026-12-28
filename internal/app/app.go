// Package app is Shrinkarr itself: the library scan, the conversion queue,
// the safe swap, and the web interface's API.
package app

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/arr"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/media"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/notify"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/plex"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/sab"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

// Version is set at build time.
var Version = "0.0.0"

// LogPath is the log file, set by main.
var LogPath string

type App struct {
	Store *store.Store
	Log   *log.Logger
	Tools *media.Tools

	Background Background
	Restart    func()

	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	quit     chan struct{}
	quitOnce sync.Once
	upd      updater
	limiter  *rateLimiter
	login    *rateLimiter

	hold media.Holder
	wake chan struct{}

	mu       sync.Mutex
	live     Live
	stopJob  context.CancelFunc
	retry    map[int]time.Time // jobs that had to wait, and when to look again
	notified map[int]time.Time
	blocked  blocked
	updSoon  bool   // update as soon as nothing's running
	intel    string // "" = not tested, "ok", or what went wrong
	scan     ScanStatus
	stopScan context.CancelFunc
	pins     map[int]time.Time
	plexMu   sync.Mutex
	index    plexIndex
	swapMu   sync.Mutex // one swap, undo or clean-up at a time
}

// Live is what the worker is doing this second.
type Live struct {
	JobID    int       `json:"jobId"`
	Stage    string    `json:"stage"`
	Progress float64   `json:"progress"`
	Left     float64   `json:"left"`     // seconds
	Holding  string    `json:"holding"`  // why it's paused
	Idle     string    `json:"idle"`     // why nothing is running
	Watching int       `json:"watching"` // Plex streams right now
	started  time.Time // this step
	begun    time.Time // the whole job
	pausedAt time.Time
	lost     time.Duration // time spent paused
}

// UserError is shown to the person as it is.
type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }
func userErr(m string) error       { return &UserError{m} }

func New(st *store.Store, l *log.Logger, t *media.Tools) *App {
	ctx, cancel := context.WithCancel(context.Background())
	plex.Version = Version
	return &App{Store: st, Log: l, Tools: t, ctx: ctx, cancel: cancel, quit: make(chan struct{}), wake: make(chan struct{}, 1),
		limiter: newRateLimiter(20, time.Minute), login: newRateLimiter(10, 15*time.Minute),
		retry: map[int]time.Time{}, notified: map[int]time.Time{}, pins: map[int]time.Time{}}
}

// Start finishes anything a crash interrupted, then begins work.
func (a *App) Start() error {
	if err := a.recover(); err != nil {
		return err
	}
	a.sweep()
	a.testIntel()
	a.every(10*time.Minute, func() { a.summary(time.Now()) })
	a.every(5*time.Second, a.workOnce)
	a.every(20*time.Second, a.tidy)
	a.every(10*time.Second, a.watch)
	a.every(5*time.Minute, a.keepProtected)
	a.every(time.Hour, a.cleanHeld)
	a.every(5*time.Minute, a.fetchSubs)
	a.every(time.Hour, a.findEnglish)
	a.every(time.Hour, func() {
		if s := a.Store.Settings(); s.SetupComplete && len(s.Folders) > 0 {
			_ = a.StartScan()
		}
	})
	a.every(6*time.Hour, func() {
		if Version != dumbVersion {
			_ = a.checkUpdate(a.ctx)
		}
	})
	return nil
}

// every runs fn now and then again after each gap; workOnce also runs when poked.
func (a *App) every(d time.Duration, fn func()) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		for {
			a.safely(fn)
			select {
			case <-a.ctx.Done():
				return
			case <-time.After(d):
			}
		}
	}()
}

func (a *App) safely(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			a.logf("something went wrong: %v", r)
		}
	}()
	fn()
}

func (a *App) Stop() {
	a.cancel()
	a.hold.Pause(false) // a frozen FFmpeg can't close
	done := make(chan struct{})
	go func() { a.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
	}
	_ = a.Store.SaveLib()
}

func (a *App) logf(f string, v ...any) { a.Log.Printf(f, v...) }

func client(name string, s store.Arr) *arr.Client {
	if !s.Ready() {
		return nil
	}
	return &arr.Client{Name: name, URL: s.URL, APIKey: string(s.APIKey)}
}
func (a *App) Radarr() *arr.Client { return client("Radarr", a.Store.Settings().Radarr) }
func (a *App) Sonarr() *arr.Client { return client("Sonarr", a.Store.Settings().Sonarr) }

// arrFor is the app that looks after a title, or nil.
func (a *App) arrFor(app string) *arr.Client {
	switch app {
	case "radarr":
		return a.Radarr()
	case "sonarr":
		return a.Sonarr()
	}
	return nil
}
func (a *App) SAB() *sab.Client {
	s := a.Store.Settings().SABnzbd
	if !s.Ready() {
		return nil
	}
	return &sab.Client{URL: s.URL, APIKey: string(s.APIKey)}
}
func (a *App) Plex() *plex.Server {
	s := a.Store.Settings()
	if s.Plex.URL == "" || s.Plex.Token == "" {
		return nil
	}
	return &plex.Server{URL: s.Plex.URL, ClientID: s.ClientID, Token: string(s.Plex.Token)}
}

func (a *App) tell(title, text string, colour int) {
	s := a.Store.Settings().Discord
	if !s.Enabled || s.WebhookURL == "" {
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, c := context.WithTimeout(context.Background(), 12*time.Second)
		defer c()
		if err := notify.Discord(ctx, string(s.WebhookURL), title, text, colour); err != nil {
			a.logf("discord: %v", err)
		}
	}()
}

func (a *App) warn(title, detail string) {
	a.logf("needs a look: %s: %s", title, detail)
	a.Store.Event("warn", title, detail)
	a.tell("Needs a look: "+title, detail, notify.Warn)
}

func (a *App) testIntel() {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		res := "ok"
		if err := a.Tools.TryIntel(a.ctx); err != nil {
			a.logf("Intel video chip test: %v", err)
			res = "FFmpeg couldn't use it on this computer."
		}
		a.mu.Lock()
		a.intel = res
		a.mu.Unlock()
		a.logf("Intel video chip: %s", res)
	}()
}

func (a *App) working() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.live.JobID != 0 }
