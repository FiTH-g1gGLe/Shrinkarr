package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/arr"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/media"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

type ScanStatus struct {
	Running  bool     `json:"running"`
	Phase    string   `json:"phase,omitempty"`
	Found    int      `json:"found"`
	Done     int      `json:"done"`
	Current  string   `json:"current,omitempty"`
	Warnings []string `json:"warnings"`
}

var videoExt = map[string]bool{".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".ts": true, ".m2ts": true,
	".mov": true, ".wmv": true, ".mpg": true, ".mpeg": true, ".webm": true, ".divx": true}

const (
	minSize = 50 << 20
	marker  = ".shrinkarr" // says "this folder belongs to Shrinkarr"
)

var smallest int64 = minSize // tests use tiny files

func init() {
	if os.Getenv("SHRINKARR_DEV_SMALL") == "1" { // developers: don't skip tiny files
		smallest = 1
	}
}

func skipDir(path, name string) bool {
	l := strings.ToLower(name)
	if l == "$recycle.bin" || l == "system volume information" || l == "@eadir" || l == ".covefs" || strings.HasPrefix(l, "poolpart.") {
		return true
	}
	_, err := os.Stat(filepath.Join(path, marker))
	return err == nil
}

func under(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (a *App) scanSet(fn func(*ScanStatus)) { a.mu.Lock(); defer a.mu.Unlock(); fn(&a.scan) }

func (a *App) StartScan() error {
	s := a.Store.Settings()
	if len(s.Folders) == 0 {
		return userErr("Choose your film and TV folders first.")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.scan.Running {
		return userErr("A scan is already running.")
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.stopScan = cancel
	a.scan = ScanStatus{Running: true, Phase: "Finding files", Warnings: []string{}}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer cancel()
		defer a.scanSet(func(x *ScanStatus) { x.Running, x.Phase, x.Current = false, "", "" })
		a.safely(func() { a.doScan(ctx, s) })
	}()
	return nil
}

type owner struct {
	app string
	t   arr.Title
}

// owners maps each title's folder to the title.
func (a *App) owners(ctx context.Context) (map[string]owner, map[string]bool) {
	out, ok := map[string]owner{}, map[string]bool{}
	for app, c := range map[string]*arr.Client{"radarr": a.Radarr(), "sonarr": a.Sonarr()} {
		if c == nil {
			continue
		}
		ts, err := c.Titles(ctx)
		if err != nil {
			a.scanSet(func(x *ScanStatus) { x.Warnings = append(x.Warnings, c.Name+": "+err.Error()) })
			continue
		}
		ok[app] = true
		for _, t := range ts {
			if t.Path != "" {
				out[pathKey(t.Path)] = owner{app, t}
			}
		}
	}
	return out, ok
}

func pathKey(p string) string { return strings.ToLower(filepath.ToSlash(filepath.Clean(p))) }

func findOwner(m map[string]owner, p string) (owner, bool) {
	for d := filepath.Dir(p); ; d = filepath.Dir(d) {
		if o, ok := m[pathKey(d)]; ok {
			return o, true
		}
		if filepath.Dir(d) == d {
			return owner{}, false
		}
	}
}

func (a *App) doScan(ctx context.Context, s store.Settings) {
	own, ownOK := a.owners(ctx)
	found := map[string]store.File{}
	subs := map[string][]string{} // subtitle files in each folder
	var failed []string           // places we couldn't see: keep what we knew about them
	bad := func(p string) {
		failed = append(failed, p)
		a.scanSet(func(x *ScanStatus) {
			if len(x.Warnings) < 10 {
				x.Warnings = append(x.Warnings, "Couldn't open "+p)
			}
		})
	}
	for _, root := range s.Folders {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				bad(p)
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if p != root && skipDir(p, d.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			if subExt[strings.ToLower(filepath.Ext(p))] {
				subs[filepath.Dir(p)] = append(subs[filepath.Dir(p)], d.Name())
			}
			if !d.Type().IsRegular() || !videoExt[strings.ToLower(filepath.Ext(p))] {
				return nil
			}
			st, err := d.Info()
			if err != nil {
				bad(p)
				return nil
			}
			if st.Size() < smallest {
				return nil
			}
			found[p] = store.File{Path: p, Root: root, Size: st.Size(), Mtime: st.ModTime().Unix()}
			if len(found)%25 == 0 {
				a.scanSet(func(x *ScanStatus) { x.Found = len(found) })
			}
			return nil
		})
	}
	if ctx.Err() != nil {
		return
	}
	var todo []store.File
	a.Store.TouchLib(func(lib map[string]store.File) {
		first := len(lib) == 0
		for p := range lib {
			if _, ok := found[p]; ok {
				continue
			}
			keep := false
			for _, f := range failed {
				keep = keep || under(p, f)
			}
			if !keep {
				delete(lib, p)
			}
		}
		for p, f := range found {
			old, had := lib[p]
			f.SideSub = sideSubs(p, subs[filepath.Dir(p)])
			f.FirstSeen, f.App, f.ArrID, f.Title, f.Year, f.Poster, f.Lang = old.FirstSeen, old.App, old.ArrID, old.Title, old.Year, old.Poster, old.Lang
			if o, ok := findOwner(own, p); ok {
				f.App, f.ArrID, f.Title, f.Year, f.Poster, f.Lang = o.app, o.t.ID, o.t.Title, o.t.Year, o.t.Poster(), o.t.Lang.Name
			} else if ownOK[old.App] {
				f.App, f.ArrID, f.Title, f.Year, f.Poster, f.Lang = "", 0, "", 0, "", ""
			}
			same := had && old.Size == f.Size && old.Mtime == f.Mtime
			if !same && !first {
				f.FirstSeen = time.Now().Unix()
			}
			if same && old.Info.Err == "" && old.Info.V == media.InfoVersion {
				f.Info = old.Info
				lib[p] = f
			} else {
				todo = append(todo, f)
			}
		}
	})
	sort.Slice(todo, func(i, j int) bool { return todo[i].Path < todo[j].Path })
	a.scanSet(func(x *ScanStatus) { x.Phase, x.Found, x.Done = "Reading files", len(found), len(found)-len(todo) })

	jobs := make(chan store.File)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				a.scanSet(func(x *ScanStatus) { x.Current = filepath.Base(f.Path) })
				f.Info = a.Tools.Probe(ctx, f.Path, f.Size)
				if ctx.Err() != nil {
					continue
				}
				a.Store.TouchLib(func(lib map[string]store.File) { lib[f.Path] = f })
				a.scanSet(func(x *ScanStatus) { x.Done++ })
			}
		}()
	}
	last := time.Now()
feed:
	for _, f := range todo {
		select {
		case jobs <- f:
		case <-ctx.Done():
			break feed
		}
		if time.Since(last) > 2*time.Minute {
			_ = a.Store.SaveLib()
			last = time.Now()
		}
	}
	close(jobs)
	wg.Wait()
	if err := a.Store.SaveLib(); err != nil {
		a.logf("couldn't save the scan: %v", err)
	}
	if ctx.Err() == nil {
		_ = a.Store.Update(func(m *store.Main) error { m.LastScan = time.Now(); return nil })
	}
}

var epRe = regexp.MustCompile(`(?i)\bs(\d{1,2})[ ._-]?e(\d{1,3})`)

// label is "S01E02" for episodes.
func label(p string) string {
	if m := epRe.FindStringSubmatch(filepath.Base(p)); m != nil {
		return strings.ToUpper("S" + pad2(m[1]) + "E" + pad2(m[2]))
	}
	return ""
}
func pad2(s string) string {
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

func titleOf(f store.File) string {
	if f.Title != "" {
		return f.Title
	}
	return strings.TrimSuffix(filepath.Base(f.Path), filepath.Ext(f.Path))
}

// Row is a library file plus what Shrinkarr thinks of it.
type Row struct {
	store.File
	media.Verdict
	Name    string  `json:"name"`
	Label   string  `json:"label,omitempty"`
	Res     string  `json:"res"`
	Codec   string  `json:"codec"`
	Sound   string  `json:"sound"`
	Saving  int64   `json:"saving"`
	Never   bool    `json:"never"`
	Settled bool    `json:"settled"`
	JobID   int     `json:"jobId,omitempty"`
	Mbps    float64 `json:"mbps"`
	// What's missing, and what's been done about it.
	NoEnglish  bool   `json:"noEnglish,omitempty"`
	NoSubs     bool   `json:"noSubs,omitempty"`
	Unlabelled bool   `json:"unlabelled,omitempty"`
	Tracks     string `json:"tracks,omitempty"`
	SubNote    string `json:"subNote,omitempty"`
	CopyNote   string `json:"copyNote,omitempty"`
}

// titleKey is the same for every copy of one film or episode.
func titleKey(app string, id int, lab, path string) string {
	if app == "" || id == 0 || app == "sonarr" && lab == "" {
		return "p:" + pathKey(strings.TrimSuffix(path, filepath.Ext(path)))
	}
	return app + ":" + itoa(id) + ":" + lab
}

// rows works out every file's verdict, including the owner's choices and
// what earlier tests found.
func (a *App) rows() []Row {
	s := a.Store.Settings()
	open, done := map[string]int{}, map[string]bool{}
	a.Store.ReadJobs(func(l []*store.Job) {
		for _, j := range l {
			if j.Open() {
				open[j.Path] = j.ID
			}
			if j.Stage == store.Done && !j.Tidy {
				done[titleKey(j.App, j.ArrID, j.Label, j.Final)] = true
			}
		}
	})
	marks := map[string]store.Mark{}
	a.Store.Read(func(m *store.Main) {
		for k, v := range m.Marks {
			marks[k] = v
		}
	})
	subs, copies := a.asks(false), a.asks(true)
	settle := time.Now().Add(-time.Duration(s.SettleDays) * 24 * time.Hour).Unix()
	var out []Row
	a.Store.ReadLib(func(lib map[string]store.File) {
		out = make([]Row, 0, len(lib))
		for _, f := range lib {
			r := makeRow(f, s, open, done, marks, settle)
			x := subs[f.Path]
			r.SubNote, r.CopyNote = x.Note, copies[f.Path].Note
			r.NoSubs = r.NoSubs && !x.Got
			out = append(out, r)
		}
	})
	return out
}

func makeRow(f store.File, s store.Settings, open map[string]int, done map[string]bool, marks map[string]store.Mark, settle int64) Row {
	plan := media.PlanTracks(f.Info, s.EnglishOnly)
	r := Row{File: f, Verdict: media.Decide(f.Info, f.Size, s.Rules, plan), NoEnglish: plan.NoEnglish, Unlabelled: plan.Unsure, Tracks: plan.Text(), Name: titleOf(f), Label: label(f.Path), Codec: media.CodecName(f.Info.Codec),
		Mbps: f.Info.VideoRate / 1e6, Settled: f.FirstSeen <= settle, JobID: open[f.Path]}
	if f.Info.Width > 0 {
		r.Res = media.Res(f.Info.Width, f.Info.Height)
	}
	var snd []string
	for _, x := range f.Info.Audio {
		snd = append(snd, media.AudioName(x))
	}
	r.Sound = strings.Join(snd, ", ")
	r.NoSubs = f.Info.Err == "" && !f.SideSub && !media.HasEnglishSubs(f.Info) && !media.UnlabelledSubs(f.Info)
	// An unwanted conversion can still have its extra tracks removed.
	leave := func(action, why string) {
		if v := media.TidyOnly(f.Info, f.Size, plan); v.Action == media.Tidy {
			r.Action, r.Reason, r.EstSize = v.Action, v.Reason, v.EstSize
			return
		}
		r.Action, r.Reason, r.EstSize = action, why, f.Size
	}
	if r.Action == media.Convert && done[titleKey(f.App, f.ArrID, r.Label, f.Path)] {
		leave(media.Look, "This came back after it was converted. It's left alone so it can't go round in circles")
	}
	if k, ok := marks[f.Path]; ok {
		if k.Never {
			r.Action, r.Reason, r.Never, r.EstSize = media.Leave, "You said never touch this", true, f.Size
		} else if k.Size == f.Size && k.Mtime == f.Mtime {
			if r.Action == media.Convert && !k.Whole {
				leave(media.Leave, k.Reason)
			} else if r.Action == media.Convert || r.Action == media.Tidy && (k.Whole || k.Tidy) {
				r.Action, r.Reason, r.EstSize = media.Leave, k.Reason, f.Size
			}
		}
	}
	if s.EnglishOnly && r.NoEnglish && !r.Never && f.Info.Err == "" && (f.Lang == "" || strings.EqualFold(f.Lang, "english")) {
		r.Action, r.EstSize = media.Look, f.Size
		r.Reason = "There's no English sound in this"
	}
	r.Saving = max(f.Size-r.EstSize, 0)
	return r
}
