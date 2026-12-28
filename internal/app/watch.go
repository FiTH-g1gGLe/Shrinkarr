package app

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/arr"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

// watch pauses the running conversion while Plex or SABnzbd needs the computer.
func (a *App) watch() {
	s := a.Store.Settings()
	ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
	defer cancel()
	why, streams := "", 0
	if s.Paused {
		why = "Paused by you"
	}
	if p := a.Plex(); p != nil {
		if ss, err := p.Sessions(ctx); err == nil {
			streams = len(ss)
			for _, x := range ss {
				if why == "" && (x.Converting || s.PauseFor == "any") {
					why = "Paused while Plex is busy with " + x.Title
				}
			}
		}
	}
	if c := a.SAB(); c != nil && why == "" {
		if snap, err := c.Snapshot(ctx); err == nil && snap.Working != nil {
			why = "Paused while SABnzbd unpacks a download"
		}
	}
	if a.ctx.Err() != nil {
		return
	}
	a.hold.Pause(why != "")
	a.setLive(func(l *Live) {
		if why != "" && l.pausedAt.IsZero() {
			l.pausedAt = time.Now()
		}
		if why == "" && !l.pausedAt.IsZero() {
			l.started = l.started.Add(time.Since(l.pausedAt)) // keep "time left" honest
			l.lost += time.Since(l.pausedAt)
			l.pausedAt = time.Time{}
		}
		l.Holding, l.Watching = why, streams
	})
}

// keepProtected puts our rule's score back when a Recyclarr sync resets it.
func (a *App) keepProtected() {
	if !a.Store.Settings().Protect {
		return
	}
	for _, c := range []*arr.Client{a.Radarr(), a.Sonarr()} {
		if c == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
		if ok, err := c.Protected(ctx); err == nil && !ok {
			if n, err := c.Protect(ctx); err != nil {
				a.logf("protection in %s: %v", c.Name, err)
			} else {
				a.logf("protection in %s: put back in %d quality profiles", c.Name, n)
				a.Store.Event("fix", "Put re-download protection back in "+c.Name, "Something, probably a Recyclarr sync, had reset it")
			}
		}
		cancel()
	}
}

type Check struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // ok | warn | error | off
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
}

func (a *App) Health(ctx context.Context) []Check {
	s := a.Store.Settings()
	out := []Check{}
	add := func(n, st, m, fix string) { out = append(out, Check{n, st, m, fix}) }
	if v := a.Tools.Version(ctx); v == "" {
		add("FFmpeg", "error", "FFmpeg won't start", "Unzip the whole Shrinkarr download again and run it once by double-clicking")
	} else if !a.Tools.HasScorer(ctx) {
		add("FFmpeg", "error", "This FFmpeg can't score picture quality", "Use the FFmpeg that comes in the Shrinkarr download")
	} else {
		add("FFmpeg", "ok", "Version "+v, "")
	}
	a.mu.Lock()
	intel := a.intel
	a.mu.Unlock()
	switch intel {
	case "":
		add("Intel video chip", "off", "Still checking", "")
	case "ok":
		add("Intel video chip", "ok", "Working: conversions can use the fast method", "")
	default:
		add("Intel video chip", "warn", "Not available, so the slow method is used. "+intel, "Update the Intel graphics driver, then restart Shrinkarr")
	}
	if p := a.Plex(); p == nil {
		add("Plex", "off", "Not connected, so Shrinkarr can't see who's watching", "Connect it in Settings → Plex")
	} else if _, err := p.Sessions(ctx); err != nil {
		add("Plex", "error", err.Error(), "Files aren't swapped until Plex answers")
	} else {
		add("Plex", "ok", "Connected to "+s.Plex.ServerName, "")
	}
	for _, x := range []struct {
		n string
		c *arr.Client
	}{{"Radarr", a.Radarr()}, {"Sonarr", a.Sonarr()}} {
		if x.c == nil {
			add(x.n, "off", "Not connected", "")
			continue
		}
		ok, err := x.c.Protected(ctx)
		switch {
		case err != nil:
			add(x.n, "error", err.Error(), "")
		case !ok:
			add(x.n, "warn", "Connected, but re-download protection is off", "Turn it on in Settings → Protection. Files aren't swapped until it is")
		default:
			add(x.n, "ok", "Connected, and protected against re-downloads", "")
		}
	}
	if c := a.SAB(); c != nil {
		if _, err := c.Test(ctx); err != nil {
			add("SABnzbd", "error", err.Error(), "")
		} else {
			add("SABnzbd", "ok", "Connected", "")
		}
	}
	for _, f := range s.Folders {
		if _, err := os.ReadDir(f); err != nil {
			add(f, "error", "Can't open this folder", "Check the drive is connected")
			continue
		}
		free, err := freeSpace(f)
		switch {
		case err != nil:
			add(f, "ok", "Folder opens", "")
		case free < int64(s.MinFreeGB)*1e9:
			add(f, "warn", human(free)+" free: new conversions wait until there's more room", "")
		default:
			add(f, "ok", human(free)+" free", "")
		}
	}
	n := len(a.jobs(func(j *store.Job) bool { return j.Held }))
	add("Holding folder", "ok", fmt.Sprintf("%d originals kept, %s", n, human(a.heldBytes())), "")
	return out
}
