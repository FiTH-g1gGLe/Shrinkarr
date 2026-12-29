// Package store keeps Shrinkarr's data in the config folder as JSON files.
// Settings, jobs and the scanned library are separate files, so progress on a
// conversion never rewrites the whole library. Writes are atomic: data goes to
// a temporary file which then replaces the old one.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/media"
)

type Settings struct {
	SetupComplete bool   `json:"setupComplete"`
	ClientID      string `json:"clientId"`
	Accent        string `json:"accent"`
	Theme         string `json:"theme"`

	Username     string `json:"username"`
	PasswordHash string `json:"passwordHash"`

	Plex    Plex    `json:"plex"`
	Radarr  Arr     `json:"radarr"`
	Sonarr  Arr     `json:"sonarr"`
	SABnzbd Arr     `json:"sabnzbd"`
	Discord Discord `json:"discord"`

	Folders []string    `json:"folders"`
	Rules   media.Rules `json:"rules"`
	Method  string      `json:"method"` // auto | intel | software
	Auto    bool        `json:"auto"`   // pick files by itself
	Review  bool        `json:"review"` // wait for a person before swapping
	From    int         `json:"from"`   // hour automatic work may start
	To      int         `json:"to"`     // hour it stops starting new files
	// PauseFor: "transcode" (Plex is converting for someone) or "any" playback.
	PauseFor   string `json:"pauseFor"`
	SettleDays int    `json:"settleDays"` // leave new arrivals alone this long
	HoldDays   int    `json:"holdDays"`   // keep originals this long
	HoldCapGB  int    `json:"holdCapGB"`  // stop automatic work above this much held
	MinFreeGB  int    `json:"minFreeGB"`
	Paused     bool   `json:"paused"`
	// Protect keeps our custom format in Radarr and Sonarr.
	Protect bool `json:"protect"`
	// Start now: automatic work ignores its hours until then.
	RunUntil time.Time `json:"runUntil"`

	EnglishOnly bool `json:"englishOnly"` // keep only English sound and subtitles
	DeleteNow   bool `json:"deleteNow"`   // delete originals once the new file is in and seen
	FetchSubs   bool `json:"fetchSubs"`   // ask Plex for missing English subtitles
	ReviewTidy  bool `json:"reviewTidy"`  // ask even when only tracks were removed
	FindEnglish bool `json:"findEnglish"` // ask Radarr/Sonarr for a copy with English sound
}

type Arr struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
	APIKey  Secret `json:"apiKey"`
}

func (a Arr) Ready() bool { return a.Enabled && a.URL != "" && a.APIKey != "" }

type Discord struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL Secret `json:"webhookUrl"`
	Every      bool   `json:"every"` // a message for every file, not just the daily summary
}

type Plex struct {
	ServerName string `json:"serverName"`
	MachineID  string `json:"machineId"`
	URL        string `json:"url"`
	Token      Secret `json:"token"`
	AccountID  int    `json:"accountId"`
}

type Session struct {
	Token   string    `json:"token"` // SHA-256 of the cookie
	Expires time.Time `json:"expires"`
}

// File is one video in the library.
type File struct {
	Path      string     `json:"path"`
	Root      string     `json:"root"`
	Size      int64      `json:"size"`
	Mtime     int64      `json:"mtime"`
	FirstSeen int64      `json:"firstSeen,omitempty"` // 0 = there since the first scan
	Info      media.Info `json:"info"`
	// What it is, from Radarr or Sonarr.
	App     string `json:"app,omitempty"`
	ArrID   int    `json:"arrId,omitempty"`
	Title   string `json:"title,omitempty"`
	Year    int    `json:"year,omitempty"`
	Poster  string `json:"poster,omitempty"`
	Lang    string `json:"lang,omitempty"`    // the title's own language, such as "Korean"
	SideSub bool   `json:"sideSub,omitempty"` // English or unlabelled subtitles in a file next to it
}

// Mark remembers a decision about a file, so it isn't tested again and again.
type Mark struct {
	Never  bool   `json:"never,omitempty"` // the owner said never touch
	Reason string `json:"reason,omitempty"`
	Whole  bool   `json:"whole,omitempty"` // no converting and no tidying
	Tidy   bool   `json:"tidy,omitempty"`  // no tidying
	Size   int64  `json:"size,omitempty"`  // only holds for this exact file
	Mtime  int64  `json:"mtime,omitempty"`
}

// Job stages, in order.
const (
	Waiting    = "waiting"
	Testing    = "testing"
	Converting = "converting"
	Checking   = "checking"
	Review     = "review" // finished, waiting for a yes
	Swapping   = "swapping"
	Done       = "done"
	Left       = "left" // tested, better left alone
	Failed     = "failed"
	Undone     = "undone"
)

type Job struct {
	ID       int       `json:"id"`
	Path     string    `json:"path"` // the original
	Final    string    `json:"final"`
	Work     string    `json:"work"` // the new file while it's being made
	Hold     string    `json:"hold"` // where the original is kept
	Root     string    `json:"root"`
	Title    string    `json:"title"`
	Label    string    `json:"label,omitempty"` // S01E02
	Year     int       `json:"year,omitempty"`
	Poster   string    `json:"poster,omitempty"`
	App      string    `json:"app,omitempty"`
	ArrID    int       `json:"arrId,omitempty"`
	Lang     string    `json:"lang,omitempty"`     // the title's own language
	InPlex   bool      `json:"inPlex,omitempty"`   // Plex had the original
	NotInArr bool      `json:"notInArr,omitempty"` // Radarr or Sonarr didn't list the original
	OldGroup string    `json:"oldGroup,omitempty"`
	Manual   bool      `json:"manual"`
	Stage    string    `json:"stage"`
	Approved bool      `json:"approved,omitempty"`
	Note     string    `json:"note,omitempty"`
	Warning  string    `json:"warning,omitempty"`
	Added    time.Time `json:"added"`
	Started  time.Time `json:"started,omitzero"`
	Ended    time.Time `json:"ended,omitzero"`

	Size     int64             `json:"size"`
	Mtime    int64             `json:"mtime"`
	NewSize  int64             `json:"newSize,omitempty"`
	NewTime  int64             `json:"newTime,omitempty"`
	Info     media.Info        `json:"info"`
	Method   string            `json:"method,omitempty"`
	Test     *media.TestResult `json:"test,omitempty"`
	Tidy     bool              `json:"tidy,omitempty"`     // only drops tracks: the picture isn't touched
	Tracks   string            `json:"tracks,omitempty"`   // what's being dropped, in words
	Foreign  bool              `json:"foreign,omitempty"`  // the title's own language is being dropped
	Seconds  float64           `json:"seconds,omitempty"`  // how long the conversion took
	Spent    float64           `json:"spent,omitempty"`    // all of it: testing, converting and checking
	Finished *media.Final      `json:"finished,omitempty"` // how the finished picture compares
	Clips    bool              `json:"clips,omitempty"`    // before and after clips are ready
	Front    time.Time         `json:"front,omitzero"`     // "Do next" was pressed

	HoldUntil time.Time `json:"holdUntil,omitzero"`
	Held      bool      `json:"held"`             // the original is still in the holding folder
	Notify    bool      `json:"notify,omitempty"` // still has to tell Radarr/Sonarr/Plex
}

// Open reports whether the job still has work to do.
func (j *Job) Open() bool {
	switch j.Stage {
	case Done, Left, Failed, Undone:
		return false
	}
	return true
}

type Event struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // fix | warn | action
	Title  string    `json:"title"`
	Detail string    `json:"detail,omitempty"`
}

type Main struct {
	Settings    Settings        `json:"settings"`
	Sessions    []Session       `json:"sessions"`
	Marks       map[string]Mark `json:"marks"`
	Events      []Event         `json:"events"`
	LastScan    time.Time       `json:"lastScan"`
	LastSummary time.Time       `json:"lastSummary"`
	// When Shrinkarr last asked for something, and how it went.
	SubAsks  map[string]Ask `json:"subAsks,omitempty"`
	CopyAsks map[string]Ask `json:"copyAsks,omitempty"`
}

type Ask struct {
	At   time.Time `json:"at"`
	Note string    `json:"note"`
	Got  bool      `json:"got,omitempty"`
}

type Jobs struct {
	Next int    `json:"next"`
	List []*Job `json:"list"`
}

type Store struct {
	mu   sync.RWMutex
	dir  string
	main Main
	jobs Jobs
	lib  map[string]File
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("can't create the data folder %s: %w", dir, err)
	}
	if err := LoadOrCreateKey(dir); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, lib: map[string]File{}}
	s.main.Settings = Settings{ClientID: "shrinkarr-" + RandomToken(12), Accent: "teal", Theme: "navy", Rules: media.DefaultRules(),
		Method: "auto", Review: true, From: 0, To: 8, PauseFor: "transcode", SettleDays: 3, HoldDays: 14, HoldCapGB: 1000, MinFreeGB: 100, Folders: []string{},
		EnglishOnly: true, DeleteNow: true, FetchSubs: true, FindEnglish: true}
	if err := load(s.file("shrinkarr.json"), &s.main); err != nil {
		return nil, err
	}
	if s.main.Marks == nil {
		s.main.Marks = map[string]Mark{}
	}
	if s.main.SubAsks == nil {
		s.main.SubAsks = map[string]Ask{}
	}
	if s.main.CopyAsks == nil {
		s.main.CopyAsks = map[string]Ask{}
	}
	if err := load(s.file("jobs.json"), &s.jobs); err != nil {
		return nil, err // never guess about half-finished swaps
	}
	var files []File
	_ = load(s.file("library.json"), &files) // only a cache: a new scan rebuilds it
	for _, f := range files {
		s.lib[f.Path] = f
	}
	return s, nil
}

func (s *Store) file(n string) string { return filepath.Join(s.dir, n) }
func (s *Store) Dir() string          { return s.dir }

func load(p string, v any) error {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s is damaged (%v): restore %s.bak", p, err, p)
	}
	return nil
}

func save(p string, v any, backup bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync() // on disk before we rely on it
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if backup {
		if old, err := os.ReadFile(p); err == nil {
			_ = os.WriteFile(p+".bak", old, 0o600)
		}
	}
	return os.Rename(tmp, p)
}

// Settings returns a copy.
func (s *Store) Settings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.main.Settings
	c.Folders = append([]string{}, c.Folders...)
	return c
}

func (s *Store) Read(fn func(*Main)) { s.mu.RLock(); defer s.mu.RUnlock(); fn(&s.main) }

func (s *Store) Update(fn func(*Main) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := fn(&s.main); err != nil {
		return err
	}
	return save(s.file("shrinkarr.json"), s.main, true)
}

func (s *Store) ReadJobs(fn func([]*Job)) { s.mu.RLock(); defer s.mu.RUnlock(); fn(s.jobs.List) }

// UpdateJobs changes jobs and has them safely on disk before returning.
func (s *Store) UpdateJobs(fn func(*Jobs)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.jobs)
	return save(s.file("jobs.json"), s.jobs, true)
}

// Job returns a copy, or nil.
func (s *Store) Job(id int) *Job {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, j := range s.jobs.List {
		if j.ID == id {
			c := *j
			return &c
		}
	}
	return nil
}

func (s *Store) UpdateJob(id int, fn func(*Job)) error {
	return s.UpdateJobs(func(d *Jobs) {
		for _, j := range d.List {
			if j.ID == id {
				fn(j)
			}
		}
	})
}

func (s *Store) ReadLib(fn func(map[string]File)) { s.mu.RLock(); defer s.mu.RUnlock(); fn(s.lib) }

// TouchLib changes the library in memory; SaveLib writes it.
func (s *Store) TouchLib(fn func(map[string]File)) { s.mu.Lock(); defer s.mu.Unlock(); fn(s.lib) }
func (s *Store) SaveLib() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	l := make([]File, 0, len(s.lib))
	for _, f := range s.lib {
		l = append(l, f)
	}
	return save(s.file("library.json"), l, false)
}

func (s *Store) Event(kind, title, detail string) {
	_ = s.Update(func(m *Main) error {
		m.Events = append(m.Events, Event{time.Now(), kind, title, detail})
		if n := len(m.Events); n > 200 {
			m.Events = m.Events[n-200:]
		}
		return nil
	})
}

func RandomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
