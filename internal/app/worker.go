package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/media"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/notify"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

func itoa(n int) string { return strconv.Itoa(n) }

// waitErr means "not now": the job goes back in the queue and tries later.
// all means nothing else could start either, such as when Plex is offline.
type waitErr struct {
	msg string
	all bool
}

func (e *waitErr) Error() string       { return e.msg }
func waitFor(f string, v ...any) error { return &waitErr{fmt.Sprintf(f, v...), false} }
func waitAll(f string, v ...any) error { return &waitErr{fmt.Sprintf(f, v...), true} }

// blocked is why automatic work can't start anything for the moment.
type blocked struct {
	why   string
	until time.Time
}

func (a *App) setLive(fn func(*Live)) { a.mu.Lock(); defer a.mu.Unlock(); fn(&a.live) }

// jobErr says why a file can't go in the queue, or nil.
func jobErr(f Row) error {
	switch {
	case f.Info.Err != "":
		return userErr("That file can't be read, so it can't be converted.")
	case f.JobID != 0:
		return userErr("That's already in the queue.")
	case f.Never:
		return userErr("You said never touch this one. Allow it again first.")
	case f.Action == media.Tidy: // only tracks go, so it doesn't matter what the picture is
	case f.Info.HDR != "" || f.Info.Interlaced || f.Info.Ours || media.Res(f.Info.Width, f.Info.Height) == "4K":
		return userErr(f.Reason + ".")
	}
	return nil
}

func newJob(f Row, manual bool) *store.Job {
	return &store.Job{Path: f.Path, Root: f.Root, Title: titleOf(f.File), Lang: f.Lang, Tidy: f.Action == media.Tidy, Label: label(f.Path), Year: f.Year, Poster: f.Poster, App: f.App, ArrID: f.ArrID,
		Final: strings.TrimSuffix(f.Path, filepath.Ext(f.Path)) + ".mkv", Manual: manual, Stage: store.Waiting, Added: time.Now(), Size: f.Size, Mtime: f.Mtime, Info: f.Info}
}

// enqueue adds jobs, skipping any that are already there.
func (a *App) enqueue(l []*store.Job) (n int, err error) {
	err = a.Store.UpdateJobs(func(d *store.Jobs) {
		open := map[string]bool{}
		for _, x := range d.List {
			if x.Open() {
				open[x.Path] = true
			}
		}
		for _, j := range l {
			if open[j.Path] {
				continue
			}
			d.Next++
			j.ID = d.Next
			c := *j
			d.List = append(d.List, &c)
			n++
		}
	})
	a.poke()
	return n, err
}

// Add puts a file in the queue. When the owner asks for it, whatever an
// earlier try decided doesn't count any more.
func (a *App) Add(path string, manual bool) (*store.Job, error) {
	if manual {
		_ = a.Store.Update(func(m *store.Main) error {
			if k, ok := m.Marks[path]; ok && !k.Never {
				delete(m.Marks, path)
			}
			return nil
		})
	}
	f, err := a.findRow(path)
	if err != nil {
		return nil, userErr("That file isn't in the library. Scan again first.")
	}
	if err := jobErr(f); err != nil {
		return nil, err
	}
	j := newJob(f, manual)
	n, err := a.enqueue([]*store.Job{j})
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, userErr("That's already in the queue.")
	}
	return j, nil
}

func (a *App) poke() {
	a.wg.Add(1)
	go func() { defer a.wg.Done(); a.safely(a.workOnce) }()
}

func inWindow(h, from, to int) bool {
	if from == to {
		return true
	}
	if from < to {
		return h >= from && h < to
	}
	return h >= from || h < to
}

// onNow reports whether automatic work may start something at this moment.
func onNow(s store.Settings, now time.Time) bool {
	return inWindow(now.Hour(), s.From, s.To) || now.Before(s.RunUntil)
}

// nextStart is when the normal hours next begin.
func nextStart(now time.Time, from int) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), from, 0, 0, 0, now.Location())
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// workOnce does the next useful thing, if there is one.
func (a *App) workOnce() {
	select {
	case a.wake <- struct{}{}: // only one at a time
	default:
		return
	}
	defer func() { <-a.wake }()
	if a.ctx.Err() != nil {
		return
	}
	s := a.Store.Settings()
	if !s.SetupComplete {
		return
	}
	idle := func(m string) { a.setLive(func(l *Live) { l.Idle = m }) }
	if s.Paused {
		idle("Paused by you")
		return
	}
	a.mu.Lock()
	block, soon := a.blocked, a.updSoon
	a.mu.Unlock()
	if soon {
		idle("Updating")
		a.updateNow()
		return
	}
	stuck := 0
	waiting := a.jobs(func(j *store.Job) bool {
		if j.Stage != store.Waiting {
			return false
		}
		if !a.ready(j.ID) {
			stuck++
			return false
		}
		return true
	})
	inOrder(waiting)
	var next *store.Job
	switch {
	case len(waiting) > 0 && waiting[0].Manual:
		next = &waiting[0]
	case !s.Auto:
		idle("Ready. Pick something to convert")
	case !onNow(s, time.Now()):
		idle(fmt.Sprintf("Automatic work starts at %02d:00", s.From))
	case a.reviewCount() >= 10:
		idle("10 titles are waiting for your OK")
	case a.heldBytes() > int64(s.HoldCapGB)*1e9:
		idle("The holding folder is full. It empties as originals reach their time limit")
	case time.Now().Before(block.until):
		idle(block.why)
	case len(waiting) > 0:
		next = &waiting[0]
	case stuck >= 5:
		idle("Waiting for files that are in use")
	default:
		c := a.candidates()
		if len(c) == 0 {
			idle("Nothing left to convert")
			for _, r := range a.rows() {
				if (r.Action == media.Convert || r.Action == media.Tidy) && !r.Settled && r.JobID == 0 {
					idle(fmt.Sprintf("Nothing's ready yet. New arrivals are left alone for %d days", s.SettleDays))
					break
				}
			}
			break
		}
		j, err := a.Add(c[0].Path, false)
		if err == nil {
			next = j
		}
	}
	if next != nil {
		idle("")
		a.process(next.ID)
	}
}

func (a *App) ready(id int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return time.Now().After(a.retry[id])
}
func (a *App) later(id int, d time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.retry[id] = time.Now().Add(d)
}

func (a *App) jobs(want func(*store.Job) bool) []store.Job {
	var out []store.Job
	a.Store.ReadJobs(func(l []*store.Job) {
		for _, j := range l {
			if want(j) {
				out = append(out, *j)
			}
		}
	})
	return out
}

func (a *App) reviewCount() int {
	return len(a.jobs(func(j *store.Job) bool { return j.Stage == store.Review && !j.Approved }))
}
func (a *App) heldBytes() (n int64) {
	for _, j := range a.jobs(func(j *store.Job) bool { return j.Held }) {
		n += j.Size
	}
	return
}

// candidates is what automatic mode would do next: new arrivals first, then
// the biggest savings.
func (a *App) candidates() []Row {
	var out []Row
	for _, r := range a.rows() {
		if (r.Action == media.Convert || r.Action == media.Tidy) && r.Settled && r.JobID == 0 {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if n, m := out[i].FirstSeen > 0, out[j].FirstSeen > 0; n != m {
			return n
		}
		if out[i].Saving != out[j].Saving {
			return out[i].Saving > out[j].Saving
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// place returns Shrinkarr's own folder on the same drive as the library, so
// moving a file in or out is instant and never a copy.
func place(root string) (string, error) {
	base := filepath.Dir(filepath.Clean(root))
	if v := filepath.VolumeName(root); v != "" {
		base = v + string(filepath.Separator)
	}
	dir := filepath.Join(base, "Shrinkarr")
	for _, d := range []string{"Work", "Held"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return "", err
		}
	}
	for name, text := range map[string]string{marker: "Shrinkarr's working folder.\n", ".plexignore": "*\n",
		"READ ME.txt": "Shrinkarr keeps your original files in Held until their time is up.\r\nUse History in Shrinkarr to put one back. Please don't tidy this folder by hand.\r\n"} {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err != nil {
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				return "", err
			}
		}
	}
	return dir, nil
}

func (a *App) picDir(id int) string { return filepath.Join(a.Store.Dir(), "pictures", itoa(id)) }

func (a *App) unchanged(j *store.Job) error {
	st, err := os.Stat(j.Path)
	if err != nil {
		return errors.New("the original isn't there any more")
	}
	if st.Size() != j.Size || st.ModTime().Unix() != j.Mtime {
		return errors.New("the original changed while it was in the queue, so this was stopped")
	}
	return nil
}

func (a *App) process(id int) {
	j := a.Store.Job(id)
	if j == nil {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	a.mu.Lock()
	a.stopJob = cancel
	a.mu.Unlock()
	a.setLive(func(l *Live) { l.begun, l.lost = time.Now(), 0 })
	defer a.setLive(func(l *Live) { *l = Live{Holding: l.Holding, Watching: l.Watching} })
	err := a.convert(ctx, j)
	if err == nil || a.ctx.Err() != nil { // shutting down: recover() puts it back in the queue
		return
	}
	a.dropWork(j)
	a.dropPics(id)
	var w *waitErr
	switch {
	case ctx.Err() != nil: // removed by the owner
		_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Stage, x.Note, x.Ended = store.Failed, "Stopped by you", time.Now() })
		a.mark(j, "You stopped this one", true) // or automatic mode would start it again
	case errors.As(err, &w):
		if w.all {
			a.later(id, 2*time.Minute)
			a.mu.Lock()
			a.blocked = blocked{w.msg, time.Now().Add(2 * time.Minute)}
			a.mu.Unlock()
		} else {
			a.later(id, 10*time.Minute)
		}
		_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Stage, x.Note = store.Waiting, w.msg })
	default:
		_ = a.Store.UpdateJob(id, func(x *store.Job) { x.Stage, x.Note, x.Ended = store.Failed, sentence(err.Error()), time.Now() })
		a.mark(j, failedText+err.Error(), true)
		a.warn(j.Title+" "+j.Label, err.Error()+". Your original hasn't been touched.")
		a.failStop()
	}
}

func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// failStop pauses everything after three failures in a row.
func (a *App) failStop() {
	l := a.jobs(func(j *store.Job) bool { return !j.Ended.IsZero() && j.Note != "Stopped by you" })
	sort.Slice(l, func(i, k int) bool { return l[i].Ended.After(l[k].Ended) })
	if len(l) < 3 {
		return
	}
	for _, j := range l[:3] {
		if j.Stage != store.Failed {
			return
		}
	}
	_ = a.Store.Update(func(m *store.Main) error { m.Settings.Paused = true; return nil })
	a.warn("Paused", "Three conversions failed in a row, so everything has been paused until you've had a look")
}

// mark stops a file being picked again. whole also rules out tidying its tracks.
func (a *App) mark(j *store.Job, why string, whole bool) {
	_ = a.Store.Update(func(m *store.Main) error {
		m.Marks[j.Path] = store.Mark{Reason: why, Size: j.Size, Mtime: j.Mtime, Tidy: j.Tidy, Whole: whole}
		return nil
	})
}

func (a *App) dropWork(j *store.Job) {
	if j.Work != "" {
		_ = os.RemoveAll(filepath.Dir(j.Work))
	}
}

// stage starts a new step with its own progress bar.
func (a *App) stage(j *store.Job, name string) func(float64) {
	j.Stage = name
	_ = a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Stage, x.Note = name, "" })
	start := time.Now()
	a.setLive(func(l *Live) { l.JobID, l.Stage, l.Progress, l.Left, l.started = j.ID, name, 0, 0, start })
	return func(p float64) {
		a.setLive(func(l *Live) {
			l.Progress = p
			if el := time.Since(l.started).Seconds(); p > 0.01 && el > 5 {
				l.Left = el/p - el
			}
		})
	}
}

func (a *App) method() (string, error) {
	switch a.Store.Settings().Method {
	case media.Software:
		return media.Software, nil
	case media.Intel:
		return media.Intel, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch a.intel {
	case "":
		return "", waitAll("Still checking what this computer can do")
	case "ok":
		return media.Intel, nil
	}
	return media.Software, nil
}

func (a *App) convert(ctx context.Context, j *store.Job) error {
	s := a.Store.Settings()
	if err := a.unchanged(j); err != nil {
		return err
	}
	if err := a.inUse(ctx, j); err != nil {
		return err
	}
	kind := ""
	if !j.Tidy {
		var err error
		if kind, err = a.method(); err != nil {
			return err
		}
	}
	j.Info.Duration = a.Tools.Length(ctx, j.Path, j.Info)
	plan := media.PlanTracks(j.Info, s.EnglishOnly)
	drops := plan.Drops(j.Info.Duration)
	dir, err := place(j.Root)
	if err != nil {
		return fmt.Errorf("couldn't make Shrinkarr's working folder: %w", err)
	}
	if free, err := freeSpace(dir); err == nil && free < j.Size+int64(s.MinFreeGB)*1e9 {
		return waitAll("Not enough free space: %s left on the drive", human(free))
	}
	work := filepath.Join(dir, "Work", fmt.Sprintf("%d-%s", j.ID, store.RandomToken(3)))
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	j.Work, j.Method = filepath.Join(work, "new.mkv"), kind
	if err := a.Store.UpdateJob(j.ID, func(x *store.Job) {
		x.Work, x.Method, x.Started, x.Test = j.Work, kind, time.Now(), nil
		x.Tracks, x.Foreign = plan.Text(), plan.LosesOriginal(j.Lang)
	}); err != nil {
		return err
	}
	if j.Tidy {
		return a.tidyUp(ctx, j, plan)
	}
	a.logf("job %d: testing %s (%s)", j.ID, j.Path, kind)
	p := a.stage(j, store.Testing)
	res, err := a.Tools.Test(ctx, &a.hold, j.Path, j.Info, kind, s.Rules, work, a.picDir(j.ID), p)
	if err != nil {
		return err
	}
	leave := func(why string) error {
		a.mark(j, why, false)
		if v := media.TidyOnly(j.Info, j.Size, plan); v.Action == media.Tidy { // the extra tracks can still go
			a.logf("job %d: the picture stays (%s), removing extra tracks", j.ID, why)
			_ = os.Remove(j.Work)
			j.Tidy, j.Method = true, ""
			if err := a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Tidy, x.Method, x.Test = true, "", nil }); err != nil {
				return err
			}
			return a.tidyUp(ctx, j, plan)
		}
		a.dropWork(j)
		a.dropPics(j.ID)
		a.logf("job %d: left alone: %s", j.ID, why)
		return a.Store.UpdateJob(j.ID, func(x *store.Job) {
			x.Stage, x.Note, x.Test, x.Ended = store.Left, why, res, time.Now()
			x.Spent = a.spent()
			slim(x)
		})
	}
	if res.Best == nil {
		return leave(res.Reason)
	}
	est := float64(j.Size) - (j.Info.VideoRate-res.Best.Rate)*j.Info.Duration/8
	if pct := (1 - est/float64(j.Size)) * 100; pct < s.Rules.MinSavePct {
		return leave(fmt.Sprintf("Would only save about %.0f%% at good quality", max(pct, 0)))
	}
	if err := a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Test = res }); err != nil {
		return err
	}
	q, start := res.Best.Q, time.Now()
	for try := 1; ; try++ {
		a.logf("job %d: converting at quality %d (score %.1f, detail %.0f%%)", j.ID, q, res.Best.VMAF, res.Best.Detail)
		p = a.stage(j, store.Converting)
		frames, err := a.Tools.Convert(ctx, &a.hold, j.Path, j.Work, j.Info, plan, s.EnglishOnly, media.Encoder{Kind: kind, Q: q}, p)
		if err != nil {
			return err
		}
		st, err := os.Stat(j.Work)
		if err != nil {
			return err
		}
		if pct := (1 - float64(st.Size())/float64(j.Size-drops)) * 100; pct < s.Rules.MinSavePct {
			return leave(fmt.Sprintf("It only came out %.0f%% smaller", max(pct, 0)))
		}
		p = a.stage(j, store.Checking)
		now, err := a.Tools.Check(ctx, &a.hold, j.Path, j.Work, st.Size(), j.Info, plan, frames, func(x float64) { p(x * 0.8) })
		if err != nil {
			return err
		}
		f, err := a.Tools.Compare(ctx, &a.hold, j.Path, j.Work, j.Info, now, work, func(x float64) { p(0.8 + x*0.19) })
		if err != nil {
			return err
		}
		if !f.Good(s.Rules) {
			a.logf("job %d: the finished picture scored %.1f, and %.1f at %.0fs", j.ID, f.VMAF, f.Low, f.At)
			lo, _ := media.Range(kind)
			if try == 1 && q-3 >= lo { // some part was harder than the samples: once more, with more data
				q -= 3
				continue
			}
			return leave("Parts of the finished file didn't look good enough")
		}
		if err := a.unchanged(j); err != nil {
			return err
		}
		clips := false
		if s.Review {
			if err := a.Tools.Clips(ctx, &a.hold, j.Path, j.Work, j.Info, now, a.picDir(j.ID)); err == nil {
				clips = true
			} else if ctx.Err() != nil {
				return ctx.Err()
			} else {
				a.logf("job %d: no clips: %v", j.ID, err)
			}
		}
		if err := a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Finished, x.Clips = &f, clips }); err != nil {
			return err
		}
		return a.finished(j, st, time.Since(start).Seconds())
	}
}

// spent is how long this job has taken so far, not counting pauses.
func (a *App) spent() float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.live.begun.IsZero() {
		return 0
	}
	return (time.Since(a.live.begun) - a.live.lost).Seconds()
}

// tidyUp makes a copy with only the wanted tracks. Nothing is re-encoded.
func (a *App) tidyUp(ctx context.Context, j *store.Job, plan media.Plan) error {
	a.logf("job %d: %s: %s", j.ID, plan.Text(), j.Path)
	p := a.stage(j, store.Converting)
	start := time.Now()
	if err := a.Tools.TidyFile(ctx, &a.hold, j.Path, j.Work, j.Info, plan, p); err != nil {
		return err
	}
	secs := time.Since(start).Seconds()
	st, err := os.Stat(j.Work)
	if err != nil {
		return err
	}
	p = a.stage(j, store.Checking)
	if _, err := a.Tools.CheckTidy(ctx, &a.hold, j.Path, j.Work, st.Size(), j.Info, plan, p); err != nil {
		return err
	}
	if err := a.unchanged(j); err != nil {
		return err
	}
	return a.finished(j, st, secs)
}

// finished hands a checked file over: to the owner, or straight to the swap.
func (a *App) finished(j *store.Job, st os.FileInfo, secs float64) error {
	s := a.Store.Settings()
	ask := s.Review && (!j.Tidy || s.ReviewTidy) // with only tracks gone, before and after look the same
	if err := a.Store.UpdateJob(j.ID, func(x *store.Job) {
		x.Stage, x.NewSize, x.NewTime, x.Seconds, x.Approved = store.Review, st.Size(), st.ModTime().Unix(), secs, !ask
		x.Spent = a.spent()
	}); err != nil {
		return err
	}
	if ask {
		title := "Ready for your OK: " + j.Title + " " + j.Label
		switch n := a.reviewCount(); {
		case s.Discord.Every || n == 1: // the first one, then not again until there's a pile
			a.tell(title, fmt.Sprintf("%s → %s", human(j.Size), human(st.Size())), notify.Info)
		case n == 10 && s.Auto:
			a.tell("10 titles are waiting for your OK", "Automatic work has stopped until you've had a look.", notify.Warn)
		}
		return nil
	}
	a.trySwap(j.ID)
	return nil
}

func human(n int64) string {
	switch f := float64(n); {
	case n >= 1e12:
		return fmt.Sprintf("%.2f TB", f/1e12)
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", f/1e9)
	default:
		return fmt.Sprintf("%.0f MB", f/1e6)
	}
}
