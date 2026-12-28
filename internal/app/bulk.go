package app

import (
	"fmt"
	"net/http"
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

// ---------- choosing files ----------

// Pick describes a group of library files.
type Pick struct {
	Show   string `json:"show"`
	Q      string `json:"q"`
	Type   string `json:"type"`
	App    string `json:"app"`
	ArrID  int    `json:"arrId"`
	Season int    `json:"season"` // -1 = all of them
	Dry    bool   `json:"dry"`    // only count
}

func seasonOf(label string) int {
	var s, e int
	if n, _ := fmt.Sscanf(label, "S%dE%d", &s, &e); n == 2 {
		return s
	}
	return -1
}

func (p Pick) match(x Row) bool {
	switch p.Show {
	case "todo":
		if x.Action != media.Convert && x.Action != media.Tidy {
			return false
		}
	case media.Convert, media.Tidy, media.Leave, media.Look:
		if x.Action != p.Show {
			return false
		}
	case "noenglish":
		if !x.NoEnglish {
			return false
		}
	case "nosubs":
		if !x.NoSubs {
			return false
		}
	case "unlabelled":
		if !x.Unlabelled {
			return false
		}
	case "dolby":
		if !x.NeedsDolby {
			return false
		}
	}
	if p.Type == "movie" && x.App != "radarr" || p.Type == "tv" && x.App != "sonarr" {
		return false
	}
	if p.ArrID != 0 && (x.App != p.App || x.ArrID != p.ArrID || p.Season >= 0 && seasonOf(x.Label) != p.Season) {
		return false
	}
	q := strings.ToLower(strings.TrimSpace(p.Q))
	return q == "" || strings.Contains(strings.ToLower(x.Name+" "+x.Label+" "+x.Path), q)
}

const bulkMax = 500

// bulkRows is what adding this group would queue, best first.
func (a *App) bulkRows(p Pick) []Row {
	var l []Row
	for _, r := range a.rows() {
		if (r.Action == media.Convert || r.Action == media.Tidy) && !r.Never && r.JobID == 0 && p.match(r) {
			l = append(l, r)
		}
	}
	sort.Slice(l, func(i, j int) bool {
		if p.ArrID == 0 && l[i].Saving != l[j].Saving {
			return l[i].Saving > l[j].Saving
		}
		return l[i].Path < l[j].Path
	})
	return l
}

// ---------- the queue's order ----------

// inOrder sorts waiting jobs: "Do next" first, then the owner's, then the rest.
func inOrder(l []store.Job) {
	sort.SliceStable(l, func(i, k int) bool {
		if !l[i].Front.Equal(l[k].Front) {
			return l[i].Front.After(l[k].Front)
		}
		if l[i].Manual != l[k].Manual {
			return l[i].Manual
		}
		return l[i].ID < l[k].ID
	})
}

// ---------- problems ----------

const failedText = "The last try failed: "

// problems are the failures nobody has dealt with yet, and swaps that Radarr,
// Sonarr or Plex still haven't noticed after an hour.
func (a *App) problems() []store.Job {
	marks := map[string]store.Mark{}
	a.Store.Read(func(m *store.Main) {
		for k, v := range m.Marks {
			if strings.HasPrefix(v.Reason, failedText) {
				marks[k] = v
			}
		}
	})
	a.Store.ReadLib(func(l map[string]store.File) {
		for k, v := range marks {
			if f := l[k]; f.Size != v.Size || f.Mtime != v.Mtime {
				delete(marks, k) // the file's been replaced or deleted since
			}
		}
	})
	last := map[string]store.Job{}
	out := []store.Job{}
	for _, j := range a.jobs(func(j *store.Job) bool { return !j.Open() }) {
		if j.Warning != "" && (j.Notify || j.Held) && time.Since(j.Ended) > time.Hour {
			out = append(out, j)
			continue
		}
		if _, ok := marks[j.Path]; ok && j.Stage == store.Failed && j.ID > last[j.Path].ID {
			last[j.Path] = j
		}
	}
	for _, j := range last {
		out = append(out, j)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Ended.After(out[k].Ended) })
	return out
}

// dismiss accepts a failure: the file is left alone and no longer shouted about.
func (a *App) dismiss(path string) {
	_ = a.Store.Update(func(m *store.Main) error {
		if k, ok := m.Marks[path]; ok && strings.HasPrefix(k.Reason, failedText) {
			k.Reason = "Left alone after a problem: " + strings.TrimPrefix(k.Reason, failedText)
			m.Marks[path] = k
		}
		return nil
	})
}

// ---------- all at once ----------

func (a *App) hBulk(w http.ResponseWriter, r *http.Request) {
	p := Pick{Season: -1}
	if err := readJSON(r, &p); err != nil {
		fail(w, err)
		return
	}
	n, total := 0, 0
	var err error
	var saving int64
	switch r.PathValue("what") {
	case "add":
		l := a.bulkRows(p)
		total = len(l)
		if len(l) > bulkMax {
			l = l[:bulkMax]
		}
		for _, x := range l {
			saving += x.Saving
		}
		n = len(l)
		if !p.Dry && n > 0 {
			var js []*store.Job
			for _, x := range l {
				if jobErr(x) == nil {
					js = append(js, newJob(x, true))
				}
			}
			n, err = a.enqueue(js)
		}
	case "approve":
		err = a.Store.UpdateJobs(func(d *store.Jobs) {
			for _, j := range d.List {
				if j.Stage == store.Review && !j.Approved {
					j.Approved = true
					n++
				}
			}
		})
		a.mu.Lock()
		a.retry = map[int]time.Time{}
		a.mu.Unlock()
		a.wg.Add(1)
		go func() { defer a.wg.Done(); a.safely(a.tidy) }()
	case "clear": // everything still waiting to start
		running := 0
		a.mu.Lock()
		running = a.live.JobID
		a.mu.Unlock()
		err = a.Store.UpdateJobs(func(d *store.Jobs) {
			var keep []*store.Job
			for _, j := range d.List {
				if j.Stage == store.Waiting && j.ID != running {
					n++
				} else {
					keep = append(keep, j)
				}
			}
			d.List = keep
		})
	case "retry", "dismiss":
		for _, j := range a.problems() {
			if j.Stage != store.Failed {
				continue
			}
			if r.PathValue("what") == "dismiss" {
				a.dismiss(j.Path)
				n++
			} else if _, e := a.Add(j.Path, true); e == nil {
				n++
			}
		}
	default:
		err = userErr("Unknown request.")
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"count": n, "total": total, "saving": saving})
}

// ---------- how long is left ----------

// eta guesses how long the remaining work takes, from how it's gone so far.
// 0 means there isn't enough to go on yet.
func (a *App) eta(todo []Row) float64 {
	var cs, cv, ts, tb float64
	nc, nt := 0, 0
	l := a.jobs(func(j *store.Job) bool { return j.Spent > 0 })
	sort.Slice(l, func(i, k int) bool { return l[i].ID > l[k].ID })
	for _, j := range l {
		if j.Tidy && nt < 20 {
			ts, tb, nt = ts+j.Spent, tb+float64(j.Size), nt+1
		} else if !j.Tidy && nc < 20 {
			cs, cv, nc = cs+j.Spent, cv+j.Info.Duration, nc+1
		}
	}
	var secs float64
	for _, r := range todo {
		if r.Action == media.Tidy {
			if tb > 0 {
				secs += float64(r.Size) * ts / tb
			} else {
				secs += float64(r.Size) / 5e7
			}
			continue
		}
		if nc < 2 || cv <= 0 {
			return 0
		}
		secs += r.Info.Duration * cs / cv
	}
	return secs
}

// queuedRows are the waiting jobs, as far as eta needs to know.
func (a *App) queuedRows() (out []Row) {
	for _, j := range a.jobs(func(j *store.Job) bool { return j.Stage == store.Waiting }) {
		r := Row{File: store.File{Size: j.Size, Info: j.Info}, Verdict: media.Verdict{Action: media.Convert}}
		if j.Tidy {
			r.Action = media.Tidy
		}
		out = append(out, r)
	}
	return
}

func hoursADay(s store.Settings) int {
	if h := (s.To - s.From + 24) % 24; h != 0 {
		return h
	}
	return 24
}

// ---------- Discord ----------

// news is for things that are nice to know: only sent to people who want every message.
func (a *App) news(title, text string, colour int) {
	if a.Store.Settings().Discord.Every {
		a.tell(title, text, colour)
	}
}

const summaryHour = 9

// summary sends one message each morning about the last day.
func (a *App) summary(now time.Time) {
	s := a.Store.Settings()
	due := time.Date(now.Year(), now.Month(), now.Day(), summaryHour, 0, 0, 0, now.Location())
	var last time.Time
	a.Store.Read(func(m *store.Main) { last = m.LastSummary })
	if !s.Discord.Enabled || now.Before(due) || !last.Before(due) {
		return
	}
	_ = a.Store.Update(func(m *store.Main) error { m.LastSummary = now; return nil })
	if text := a.summaryText(now.Add(-24 * time.Hour)); text != "" {
		a.tell("Your last 24 hours", text, notify.Good)
	}
}

func (a *App) summaryText(since time.Time) string {
	shrunk, tidied, left := 0, 0, 0
	var saved, all int64
	for _, j := range a.jobs(func(j *store.Job) bool { return !j.Open() }) {
		if j.Stage == store.Done {
			all += j.Size - j.NewSize
		}
		if j.Ended.Before(since) {
			continue
		}
		switch {
		case j.Stage == store.Done && j.Tidy:
			tidied++
			saved += j.Size - j.NewSize
		case j.Stage == store.Done:
			shrunk++
			saved += j.Size - j.NewSize
		case j.Stage == store.Left:
			left++
		}
	}
	var l []string
	if shrunk+tidied > 0 {
		l = append(l, fmt.Sprintf("%d shrunk and %d tidied, saving %s. That's %s altogether.", shrunk, tidied, human(max(saved, 0)), human(max(all, 0))))
	}
	if left > 0 {
		l = append(l, fmt.Sprintf("%d left alone, because it wasn't worth it.", left))
	}
	if n := a.reviewCount(); n > 0 {
		l = append(l, fmt.Sprintf("%d waiting for your OK.", n))
	}
	if n := len(a.problems()); n > 0 {
		l = append(l, fmt.Sprintf("%d with a problem. See History, then Problems.", n))
	}
	return strings.Join(l, "\n")
}

// ---------- housekeeping ----------

// slim drops details a finished job no longer needs, so the list stays small.
func slim(j *store.Job) {
	j.Info = media.Info{V: j.Info.V, Duration: j.Info.Duration}
	if j.Test != nil {
		j.Test = &media.TestResult{Best: j.Test.Best, Reason: j.Test.Reason, Tried: []media.Score{}}
	}
	j.Clips = false
}

func (a *App) dropPics(id int) { _ = os.RemoveAll(a.picDir(id)) }

// sweep clears up after versions that never did.
func (a *App) sweep() {
	open := map[string]bool{}
	_ = a.Store.UpdateJobs(func(d *store.Jobs) {
		for _, j := range d.List {
			if j.Open() {
				open[strconv.Itoa(j.ID)] = true
			} else {
				slim(j)
			}
		}
	})
	dir := filepath.Join(a.Store.Dir(), "pictures")
	l, _ := os.ReadDir(dir)
	for _, e := range l {
		if !open[e.Name()] {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}
