package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/arr"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/media"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/notify"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

const undoing = "undoing"

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// inUse says "not now" while someone is watching the file, or Radarr/Sonarr
// is downloading a new copy. If Plex can't be asked, it waits rather than guesses.
func (a *App) inUse(ctx context.Context, j *store.Job) error {
	if p := a.Plex(); p != nil {
		ss, err := p.Sessions(ctx)
		if err != nil {
			return waitAll("Waiting for Plex: %v", err)
		}
		for _, s := range ss {
			for _, f := range s.Files {
				if arr.SamePath(f, j.Path) || arr.SamePath(f, j.Final) {
					return waitFor("Someone's watching this now")
				}
			}
		}
	}
	if c := a.arrFor(j.App); c != nil && j.ArrID > 0 {
		busy, err := c.Busy(ctx, j.ArrID)
		if err != nil {
			return waitAll("Waiting for %s: %v", c.Name, err)
		}
		if busy {
			return waitFor("%s is downloading a new copy", c.Name)
		}
	}
	return nil
}

// trySwap puts the new file in place, if it's safe to right now.
func (a *App) trySwap(id int) {
	a.swapMu.Lock()
	defer a.swapMu.Unlock()
	j := a.Store.Job(id)
	if j == nil || j.Stage != store.Review || !j.Approved {
		return
	}
	err := a.swap(a.ctx, j)
	var w *waitErr
	switch {
	case err == nil:
		a.finishNotice(id)
	case errors.As(err, &w):
		a.later(id, 2*time.Minute)
		_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Note = w.msg })
	default:
		a.dropWork(j)
		_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Stage, x.Note, x.Ended = store.Failed, sentence(err.Error()), time.Now() })
		a.dropPics(id)
		a.mark(j, failedText+err.Error(), true)
		a.warn(j.Title+" "+j.Label, err.Error())
		a.failStop()
	}
}

func (a *App) swap(ctx context.Context, j *store.Job) error {
	if err := a.unchanged(j); err != nil {
		return err
	}
	if st, err := os.Stat(j.Work); err != nil || st.Size() != j.NewSize {
		return errors.New("the converted file has gone missing or changed. Your original is untouched")
	}
	if err := a.inUse(ctx, j); err != nil {
		return err
	}
	if c := a.arrFor(j.App); c != nil && j.ArrID > 0 {
		ok, err := c.Protected(ctx)
		if err != nil {
			return waitFor("Waiting for %s: %v", c.Name, err)
		}
		if !ok {
			return waitFor("Turn on re-download protection in Settings first")
		}
		if f, err := c.FileAt(ctx, j.ArrID, j.Path); err != nil {
			return waitFor("Waiting for %s: %v", c.Name, err)
		} else if f != nil {
			j.OldGroup = f.Group
		} else {
			j.NotInArr = true
		}
	}
	if !arr.SamePath(j.Final, j.Path) && exists(j.Final) {
		return errors.New("there's already another file called " + filepath.Base(j.Final) + " next to it")
	}
	if p := a.Plex(); p != nil {
		k, err := a.plexKey(ctx, p, j.Path)
		if err != nil {
			return waitFor("Waiting for Plex: %v", err)
		}
		j.InPlex = k != ""
	}
	dir, err := place(j.Root)
	if err != nil {
		return err
	}
	held := filepath.Join(dir, "Held", itoa(j.ID))
	if err := os.MkdirAll(held, 0o755); err != nil {
		return err
	}
	j.Hold = filepath.Join(held, filepath.Base(j.Path))
	if exists(j.Hold) {
		return errors.New("the holding folder already has a file with this name")
	}
	// Written down (and on disk) before anything moves: see recover().
	if err := a.Store.UpdateJob(j.ID, func(x *store.Job) {
		x.Stage, x.Hold, x.OldGroup, x.InPlex, x.NotInArr, x.Note = store.Swapping, j.Hold, j.OldGroup, j.InPlex, j.NotInArr, ""
	}); err != nil {
		return err
	}
	if err := os.Rename(j.Path, j.Hold); err != nil {
		_ = a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Stage = store.Review })
		if exists(j.Path) {
			return waitFor("The original is in use by another program")
		}
		return fmt.Errorf("couldn't move the original: %w", err)
	}
	if err := os.Rename(j.Work, j.Final); err != nil {
		if back := os.Rename(j.Hold, j.Path); back != nil {
			return fmt.Errorf("couldn't put the new file in place, or the original back. The original is safe at %s", j.Hold)
		}
		return fmt.Errorf("couldn't put the new file in place, so the original was put back: %w", err)
	}
	return a.swapped(j)
}

// swapped records a finished swap.
func (a *App) swapped(j *store.Job) error {
	s := a.Store.Settings()
	keep, kept := time.Duration(s.HoldDays)*24*time.Hour, fmt.Sprintf("The original is kept for %d days.", s.HoldDays)
	if s.DeleteNow && !j.Foreign { // still held until Radarr, Sonarr and Plex agree
		keep, kept = 0, "The original goes as soon as your other apps have seen the new file."
	}
	if err := a.Store.UpdateJob(j.ID, func(x *store.Job) {
		x.Stage, x.Held, x.Notify, x.Ended, x.HoldUntil, x.Note = store.Done, true, true, time.Now(), time.Now().Add(keep), ""
		slim(x)
	}); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(j.Work))
	a.dropPics(j.ID)
	a.relist(j.Path, j.Final)
	a.logf("job %d: swapped in %s (%s → %s)", j.ID, j.Final, human(j.Size), human(j.NewSize))
	verb := "Shrunk "
	if j.Tidy {
		verb = "Tidied "
	}
	a.Store.Event("fix", verb+strings.TrimSpace(j.Title+" "+j.Label), human(j.Size)+" → "+human(j.NewSize))
	a.news(verb+j.Title+" "+j.Label, fmt.Sprintf("%s → %s. %s", human(j.Size), human(j.NewSize), kept), notify.Good)
	return nil
}

// relist updates the library after a file moved.
func (a *App) relist(old, now string) {
	st, err := os.Stat(now)
	var info media.Info
	if err == nil {
		info = a.Tools.Probe(a.ctx, now, st.Size())
	}
	a.Store.TouchLib(func(l map[string]store.File) {
		f, ok := l[old]
		if !ok {
			f = l[now]
		}
		delete(l, old)
		if err == nil && f.Path != "" {
			f.Path, f.Size, f.Mtime = now, st.Size(), st.ModTime().Unix()
			f.Info = info
			l[now] = f
		}
	})
	_ = a.Store.SaveLib()
}

// tidy swaps in files that were approved and finishes telling the other apps.
// It runs alongside conversions, so neither has to wait for the other.
func (a *App) tidy() {
	for _, j := range a.jobs(func(j *store.Job) bool { return j.Stage == store.Review && j.Approved }) {
		if a.ready(j.ID) {
			a.trySwap(j.ID)
		}
	}
	a.swapMu.Lock()
	defer a.swapMu.Unlock()
	a.finishNotices()
}

// finishNotices tells Radarr, Sonarr and Plex about files that changed, and
// keeps trying until each of them agrees.
func (a *App) finishNotices() {
	for _, j := range a.jobs(func(j *store.Job) bool { return j.Notify }) {
		a.mu.Lock()
		due := time.Now().After(a.notified[j.ID])
		a.mu.Unlock()
		if due {
			a.finishNotice(j.ID)
		}
	}
}

func (a *App) finishNotice(id int) {
	j := a.Store.Job(id)
	if j == nil || !j.Notify {
		return
	}
	a.mu.Lock()
	gap := 3 * time.Minute // often at first, then now and again
	switch age := time.Since(j.Ended); {
	case age > 24*time.Hour:
		gap = 6 * time.Hour
	case age > time.Hour:
		gap = 30 * time.Minute
	}
	a.notified[id] = time.Now().Add(gap)
	a.mu.Unlock()
	path, group := j.Final, arr.Group
	if j.Tidy { // still the same release, so upgrades carry on as normal
		group = j.OldGroup
	}
	if j.Stage == store.Undone {
		path, group = j.Path, j.OldGroup
	}
	warning := ""
	if !exists(path) {
		// Something else replaced it since: there's nothing left to announce.
		_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Notify, x.Warning = false, "The file has been moved or replaced since" })
		return
	}
	if err := a.tellArr(a.ctx, j, path, group); err != nil {
		warning = err.Error()
	}
	if p := a.Plex(); p != nil {
		if err := a.tellPlex(a.ctx, path); err != nil {
			warning = strings.TrimSpace(warning + " " + err.Error())
		} else if j.InPlex {
			if st, err := os.Stat(path); err == nil {
				if seen, err := a.plexSees(a.ctx, path, st.Size()); err != nil {
					a.logf("job %d: asking Plex about %s: %v", id, path, err)
					warning = strings.TrimSpace(warning + " Couldn't check with Plex")
				} else if !seen {
					warning = strings.TrimSpace(warning + " " + errPlexLate.Error())
				}
			}
		}
	}
	if a.ctx.Err() != nil {
		return
	}
	if warning != "" && !j.Held && time.Since(j.Ended) > 24*time.Hour {
		// Nothing depends on the answer any more: the original has gone.
		_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Notify, x.Warning = false, sentence(warning)+". The file itself is fine" })
		return
	}
	_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Notify, x.Warning = warning != "", sentence(warning) })
	if warning != "" && j.Warning == "" {
		a.logf("job %d: %s (will try again)", id, warning)
	}
	if warning == "" {
		a.dropDue()
	}
}

func (a *App) tellArr(ctx context.Context, j *store.Job, path, group string) error {
	c := a.arrFor(j.App)
	if c == nil || j.ArrID == 0 {
		return nil
	}
	if err := c.Rescan(ctx, j.ArrID); err != nil {
		return err
	}
	f, err := c.FileAt(ctx, j.ArrID, path)
	if err != nil {
		return err
	}
	if f == nil {
		if j.NotInArr { // it never knew about this file, so there's nothing to wait for
			return nil
		}
		if why := c.WhyNot(ctx, j.ArrID, path); why != "" {
			return fmt.Errorf("%s won't list the new file: %s", c.Name, strings.TrimRight(why, ". "))
		}
		return fmt.Errorf("%s hasn't picked up the new file yet", c.Name)
	}
	if st, err := os.Stat(path); err == nil && st.Size() != f.Size {
		return fmt.Errorf("%s still shows the old size", c.Name)
	}
	if j.Tidy && group == "" {
		return nil
	}
	return c.SetGroup(ctx, f.ID, group)
}

func (a *App) tellPlex(ctx context.Context, path string) error {
	p := a.Plex()
	libs, err := p.Libraries(ctx)
	if err != nil {
		return err
	}
	for _, l := range libs {
		for _, loc := range l.Location {
			if under(pathKey(path), pathKey(loc.Path)) {
				return p.ScanPath(ctx, l.Key, filepath.Dir(path))
			}
		}
	}
	return nil // not in a Plex library
}

// Undo puts the original back.
func (a *App) Undo(id int) error {
	a.swapMu.Lock()
	defer a.swapMu.Unlock()
	j := a.Store.Job(id)
	if j == nil || j.Stage != store.Done || !j.Held {
		return userErr("The original isn't being kept any more, so this can't be undone.")
	}
	if !exists(j.Hold) {
		return userErr("The original isn't in the holding folder. Look in " + filepath.Dir(j.Hold) + ".")
	}
	if st, err := os.Stat(j.Final); err == nil && st.Size() != j.NewSize {
		return userErr("This file has been replaced by something else since. Undoing would overwrite it.")
	}
	if !arr.SamePath(j.Path, j.Final) && exists(j.Path) {
		return userErr("There's already a file where the original used to be.")
	}
	if err := a.inUse(a.ctx, j); err != nil {
		return userErr(sentence(err.Error()) + ". Try again in a bit.")
	}
	if err := a.Store.UpdateJob(id, func(x *store.Job) { x.Stage = undoing }); err != nil {
		return err
	}
	bin := filepath.Join(filepath.Dir(j.Hold), "shrunk.mkv.old")
	if exists(j.Final) {
		if err := os.Rename(j.Final, bin); err != nil {
			_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Stage = store.Done })
			return userErr("The file is in use by another program. Try again in a bit.")
		}
	}
	if err := os.Rename(j.Hold, j.Path); err != nil {
		_ = os.Rename(bin, j.Final)
		_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Stage = store.Done })
		return fmt.Errorf("couldn't put the original back: %w", err)
	}
	return a.undone(j)
}

func (a *App) undone(j *store.Job) error {
	_ = os.Remove(filepath.Join(filepath.Dir(j.Hold), "shrunk.mkv.old"))
	_ = os.Remove(filepath.Dir(j.Hold))
	if err := a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Stage, x.Held, x.Notify, x.Note = store.Undone, false, true, "Original put back" }); err != nil {
		return err
	}
	_ = a.Store.Update(func(m *store.Main) error { m.Marks[j.Path] = store.Mark{Never: true}; return nil })
	a.relist(j.Final, j.Path)
	a.Store.Event("action", "Put back "+strings.TrimSpace(j.Title+" "+j.Label), "It's marked Never touch")
	a.mu.Lock()
	delete(a.notified, j.ID)
	a.mu.Unlock()
	return nil
}

// cleanHeld deletes originals whose time is up, but only when the new file is
// still exactly where and what it should be.
func (a *App) cleanHeld() {
	a.swapMu.Lock()
	defer a.swapMu.Unlock()
	a.dropDue()
}

func (a *App) dropDue() {
	for _, j := range a.jobs(func(j *store.Job) bool {
		return j.Stage == store.Done && j.Held && !j.Notify && time.Now().After(j.HoldUntil)
	}) {
		if st, err := os.Stat(j.Final); err != nil || st.Size() != j.NewSize {
			const why = "Its time is up, but the new file has moved or changed, so the original was kept. Delete it from History if you don't need it"
			if j.Warning != why {
				_ = a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Warning = why })
				a.warn(j.Title+" "+j.Label, why)
			}
			continue
		}
		a.dropHeld(&j)
	}
}

func (a *App) dropHeld(j *store.Job) error {
	if err := os.Remove(j.Hold); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.Remove(filepath.Dir(j.Hold))
	a.logf("job %d: deleted the held original %s", j.ID, j.Hold)
	return a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Held, x.Warning = false, "" })
}

// recover runs at start-up and finishes or reverses whatever a crash or power
// cut interrupted. Where the files are says how far it got.
func (a *App) recover() error {
	for _, j := range a.jobs(func(j *store.Job) bool { return j.Open() }) {
		switch j.Stage {
		case store.Testing, store.Converting, store.Checking:
			a.dropWork(&j)
			_ = a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Stage, x.Note, x.Work = store.Waiting, "Restarted after an interruption", "" })
		case store.Swapping:
			held, there := exists(j.Hold), exists(j.Final)
			switch {
			case !held && exists(j.Path): // nothing had moved yet
				_ = a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Stage = store.Review })
			case held && !there && exists(j.Work):
				if err := os.Rename(j.Work, j.Final); err != nil {
					return fmt.Errorf("a swap was interrupted and couldn't be finished. The original is safe at %s: %w", j.Hold, err)
				}
				_ = a.swapped(&j)
			case held && there:
				_ = a.swapped(&j)
			case held:
				if err := os.Rename(j.Hold, j.Path); err != nil {
					return fmt.Errorf("a swap was interrupted. The original is safe at %s: %w", j.Hold, err)
				}
				_ = a.Store.UpdateJob(j.ID, func(x *store.Job) {
					x.Stage, x.Note, x.Ended = store.Failed, "Interrupted, so the original was put back", time.Now()
				})
			default: // the drive may simply not be there yet
				return fmt.Errorf("can't find %s or its held original. Is the drive connected? Shrinkarr won't start until it is", j.Path)
			}
		case undoing:
			switch held, there := exists(j.Hold), exists(j.Final); {
			case held && there:
				_ = a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Stage = store.Done })
			case held:
				if err := os.Rename(j.Hold, j.Path); err != nil {
					return fmt.Errorf("an undo was interrupted. The original is safe at %s: %w", j.Hold, err)
				}
				_ = a.undone(&j)
			default:
				_ = a.undone(&j)
			}
		}
	}
	return nil
}
