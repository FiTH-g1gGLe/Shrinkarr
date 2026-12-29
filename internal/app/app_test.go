package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/media"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

type rig struct {
	t         *testing.T
	a         *App
	lib, film string
	arr       *fakeArr
	plex      *fakePlex
	conf      string
}

var master []byte // one real test film, made once

func newRig(t *testing.T, ext string) *rig {
	tl, err := media.FindTools(os.Getenv("SHRINKARR_FFMPEG"))
	if err != nil || !tl.HasScorer(context.Background()) {
		t.Skip("needs an FFmpeg with the quality scorer")
	}
	smallest = 1
	base := t.TempDir()
	lib := filepath.Join(base, "Films")
	dir := filepath.Join(lib, "Test Film (2020)")
	os.MkdirAll(dir, 0o755)
	film := filepath.Join(dir, "Test Film (2020) – Remux-1080p"+ext)
	if master == nil {
		m := filepath.Join(base, "m.mkv")
		if o, err := exec.Command(tl.FFmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=640x360:r=24:d=5,noise=alls=4:allf=t", "-f", "lavfi", "-i", "sine=d=5",
			"-c:v", "libx264", "-preset", "ultrafast", "-crf", "3", "-c:a", "ac3", m).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, o)
		}
		master, _ = os.ReadFile(m)
	}
	os.WriteFile(film, master, 0o644)
	r := &rig{t: t, lib: lib, film: film, conf: filepath.Join(base, "conf")}
	r.arr, r.plex = newFakeArr(t, dir), newFakePlex(t, lib)
	st, err := store.Open(r.conf)
	if err != nil {
		t.Fatal(err)
	}
	r.a = New(st, log.New(io.Discard, "", 0), tl)
	r.a.intel = "none here"
	r.a.set(func(s *store.Settings) error {
		s.DeleteNow = false
		s.SetupComplete, s.Folders, s.MinFreeGB, s.SettleDays = true, []string{lib}, 0, 0
		s.Radarr = store.Arr{Enabled: true, URL: r.arr.srv.URL, APIKey: "key"}
		s.Plex = store.Plex{URL: r.plex.srv.URL, Token: "tok", ServerName: "Bert"}
		s.Rules = media.Rules{Over1080: 1, Over720: 1, OverSD: 0.5, MinSavePct: 10, MinVMAF: 80, MinWorst: 60, MinDetail: 5}
		return nil
	})
	t.Cleanup(func() { r.a.cancel(); r.a.wg.Wait() })
	r.scan()
	return r
}

func (r *rig) scan() {
	r.t.Helper()
	if err := r.a.StartScan(); err != nil {
		r.t.Fatal(err)
	}
	for range 400 {
		time.Sleep(25 * time.Millisecond)
		r.a.mu.Lock()
		on := r.a.scan.Running
		r.a.mu.Unlock()
		if !on {
			return
		}
	}
	r.t.Fatal("scan stuck")
}

func (r *rig) convert() *store.Job {
	r.t.Helper()
	j, err := r.a.Add(r.film, true)
	if err != nil {
		r.t.Fatal(err)
	}
	r.a.wg.Wait()
	r.a.workOnce()
	return r.a.Store.Job(j.ID)
}

func same(p string, want []byte) bool { b, _ := os.ReadFile(p); return bytes.Equal(b, want) }

func TestWholeJourney(t *testing.T) {
	r := newRig(t, ".mkv")
	rows := r.a.rows()
	if len(rows) != 1 || rows[0].Name != "Test Film" || rows[0].Action != media.Convert || rows[0].Poster != "https://image.tmdb.org/t/p/w342/x.jpg" {
		t.Fatalf("%+v", rows)
	}
	j := r.convert()
	if j.Stage != store.Review || j.NewSize == 0 || j.NewSize >= j.Size {
		t.Fatalf("%+v", j)
	}
	if !same(r.film, master) {
		t.Fatal("the original changed before anyone said yes")
	}
	if _, err := os.Stat(filepath.Join(r.a.picDir(j.ID), "after0.jpg")); err != nil {
		t.Fatal("no comparison pictures")
	}
	approve := func() *store.Job {
		r.a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Approved = true })
		r.a.trySwap(j.ID)
		return r.a.Store.Job(j.ID)
	}
	// Each of these must hold the swap back, with the original in place.
	if got := approve(); got.Stage != store.Review || !same(r.film, master) {
		t.Fatalf("swapped without protection: %+v", got)
	}
	if n, err := r.a.Radarr().Protect(context.Background()); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	r.a.set(func(s *store.Settings) error { s.Protect = true; return nil })
	r.plex.watching = r.film
	if got := approve(); got.Stage != store.Review || got.Note != "Someone's watching this now" {
		t.Fatalf("%+v", got)
	}
	r.plex.watching, r.plex.down = "", true
	if got := approve(); got.Stage != store.Review {
		t.Fatal("swapped while Plex couldn't be asked")
	}
	r.plex.down, r.arr.busy = false, true
	if got := approve(); got.Stage != store.Review {
		t.Fatal("swapped during a download")
	}
	r.arr.busy = false
	got := approve()
	if got.Stage != store.Done || !got.Held || got.Notify || got.Warning != "" {
		t.Fatalf("%+v", got)
	}
	if !same(got.Hold, master) || same(r.film, master) {
		t.Fatal("files aren't where they should be")
	}
	if r.arr.file["releaseGroup"] != "Shrinkarr" || r.arr.file["size"] != float64(got.NewSize) || len(r.plex.scans) != 1 {
		t.Fatalf("%v %v", r.arr.file, r.plex.scans)
	}
	r.scan()
	if rows = r.a.rows(); len(rows) != 1 || rows[0].Action != media.Leave || !rows[0].Info.Ours {
		t.Fatalf("would convert it again: %+v", rows)
	}
	// A Recyclarr sync resets our score; it's put back.
	r.arr.profiles[0]["formatItems"] = []any{map[string]any{"format": 77.0, "score": 0.0}}
	r.a.keepProtected()
	if ok, _ := r.a.Radarr().Protected(context.Background()); !ok {
		t.Fatal("protection wasn't put back")
	}
	// The original isn't deleted early, or if the new file isn't right.
	r.a.cleanHeld()
	if !same(got.Hold, master) {
		t.Fatal("deleted too soon")
	}
	r.a.Store.UpdateJob(j.ID, func(x *store.Job) { x.HoldUntil = time.Now().Add(-time.Hour) })
	good, _ := os.ReadFile(r.film)
	os.WriteFile(r.film, good[:100], 0o644)
	r.a.cleanHeld()
	if !same(got.Hold, master) {
		t.Fatal("deleted the only good copy")
	}
	if r.a.Undo(j.ID) == nil {
		t.Fatal("undo overwrote a file that isn't ours")
	}
	os.WriteFile(r.film, good, 0o644)
	r.arr.noEditor = true
	if err := r.a.Undo(j.ID); err != nil {
		t.Fatal(err)
	}
	r.a.wg.Wait()
	r.a.tidy()
	if !same(r.film, master) || exists(got.Hold) || r.arr.file["releaseGroup"] != "FraMeSToR" {
		t.Fatalf("undo didn't restore everything: %v", r.arr.file)
	}
	if rows = r.a.rows(); rows[0].Action != media.Leave || !rows[0].Never {
		t.Fatalf("undone film would be converted again: %+v", rows[0])
	}
}

func TestCleanUpAndComeBack(t *testing.T) {
	r := newRig(t, ".mp4") // becomes .mkv
	r.a.Radarr().Protect(context.Background())
	r.a.set(func(s *store.Settings) error { s.Review, s.Protect = false, true; return nil })
	j := r.convert()
	if j.Stage != store.Done || filepath.Ext(j.Final) != ".mkv" || exists(r.film) || !exists(j.Final) || r.arr.file["releaseGroup"] != "Shrinkarr" {
		t.Fatalf("%+v %v", j, r.arr.file)
	}
	r.a.Store.UpdateJob(j.ID, func(x *store.Job) { x.HoldUntil = time.Now().Add(-time.Hour) })
	r.a.cleanHeld()
	if exists(j.Hold) || r.a.Store.Job(j.ID).Held {
		t.Fatal("not cleaned up")
	}
	// Radarr replaces it: it mustn't go round in circles.
	os.Remove(j.Final)
	os.WriteFile(r.film, master, 0o644)
	r.scan()
	if rows := r.a.rows(); len(rows) != 1 || rows[0].Action != media.Look {
		t.Fatalf("%+v", rows)
	}
	if len(r.a.candidates()) != 0 {
		t.Fatal("a film that came back is still in line")
	}
}

// Every point a power cut could hit during a swap or an undo.
func TestPowerCuts(t *testing.T) {
	for _, c := range []struct {
		name, stage       string
		orig, hold, final bool // which files exist (Path == Final here, so "final" means the new one is in place)
		work              bool
		want              string
		origBack          bool
	}{
		{"before anything moved", store.Swapping, true, false, false, true, store.Review, true},
		{"original moved, new not in", store.Swapping, false, true, false, true, store.Done, false},
		{"original moved, new lost", store.Swapping, false, true, false, false, store.Failed, true},
		{"both moved", store.Swapping, false, true, true, false, store.Done, false},
		{"undo not begun", undoing, false, true, true, false, store.Done, false},
		{"undo half way", undoing, false, true, false, false, store.Undone, true},
		{"undo finished", undoing, true, false, false, false, store.Undone, true},
		{"while converting", store.Converting, true, false, false, true, store.Waiting, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			p := func(n string) string { return filepath.Join(base, n) }
			os.MkdirAll(p("w"), 0o755)
			os.MkdirAll(p("h"), 0o755)
			put := func(on bool, f, s string) {
				if on {
					os.WriteFile(f, []byte(s), 0o644)
				}
			}
			film, hold, work := p("film.mkv"), p("h/film.mkv"), p("w/new.mkv")
			put(c.orig, film, "original")
			put(c.final, film, "new")
			put(c.hold, hold, "original")
			put(c.work, work, "new")
			st, _ := store.Open(p("conf"))
			tl, err := media.FindTools(os.Getenv("SHRINKARR_FFMPEG"))
			if err != nil {
				t.Skip(err)
			}
			st.UpdateJobs(func(d *store.Jobs) {
				d.List = []*store.Job{{ID: 1, Path: film, Final: film, Work: work, Hold: hold, Stage: c.stage, NewSize: 3, Size: 8, Held: c.stage == undoing}}
			})
			st2, err := store.Open(p("conf")) // as after a restart
			if err != nil {
				t.Fatal(err)
			}
			a := New(st2, log.New(io.Discard, "", 0), tl)
			if err := a.recover(); err != nil {
				t.Fatal(err)
			}
			if got := st2.Job(1).Stage; got != c.want {
				t.Errorf("stage %s, want %s", got, c.want)
			}
			want := "new"
			if c.origBack {
				want = "original"
			}
			if !same(film, []byte(want)) {
				t.Errorf("the film should be the %s version", want)
			}
			if !c.origBack && !same(hold, []byte("original")) {
				t.Error("the original was lost")
			}
		})
	}
	// A missing drive stops start-up instead of guessing.
	st, _ := store.Open(filepath.Join(t.TempDir(), "c"))
	st.UpdateJobs(func(d *store.Jobs) {
		d.List = []*store.Job{{ID: 1, Path: "/gone/a.mkv", Final: "/gone/a.mkv", Work: "/gone/w/n.mkv", Hold: "/gone/h/a.mkv", Stage: store.Swapping}}
	})
	if New(st, log.New(io.Discard, "", 0), nil).recover() == nil {
		t.Error("started with the drive missing")
	}
}

func TestOfflineDriveKeepsLibrary(t *testing.T) {
	r := newRig(t, ".mkv")
	os.Rename(r.lib, r.lib+"x")
	r.scan()
	if len(r.a.rows()) != 1 {
		t.Fatal("an unplugged drive wiped the library")
	}
	os.Rename(r.lib+"x", r.lib)
}

func TestWindow(t *testing.T) {
	for _, c := range []struct {
		h, f, to int
		want     bool
	}{{3, 0, 8, true}, {8, 0, 8, false}, {23, 22, 6, true}, {5, 22, 6, true}, {12, 22, 6, false}, {12, 5, 5, true}} {
		if inWindow(c.h, c.f, c.to) != c.want {
			t.Error(c)
		}
	}
}

func TestSignIn(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	a := New(st, log.New(io.Discard, "", 0), nil)
	h := a.Handler(fstest.MapFS{"index.html": {Data: []byte("hi")}})
	do := func(method, path, remote string, body any, ck *http.Cookie, hdr bool) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.RemoteAddr = remote + ":1234"
		if ck != nil {
			r.AddCookie(ck)
		}
		if hdr {
			r.Header.Set("X-Shrinkarr", "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	acc := map[string]string{"username": "g1gGLe", "password": "long enough"}
	if do("POST", "/api/v1/setup/account", "8.8.8.8", acc, nil, true).Code != 403 {
		t.Error("someone on the internet could claim it")
	}
	if do("POST", "/api/v1/setup/account", "192.168.1.5", acc, nil, false).Code != 403 {
		t.Error("another website could claim it")
	}
	w := do("POST", "/api/v1/setup/account", "192.168.1.5", acc, nil, true)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	ck := w.Result().Cookies()[0]
	if do("POST", "/api/v1/setup/account", "192.168.1.6", acc, nil, true).Code == 200 {
		t.Error("a second person could claim it")
	}
	for _, p := range []string{"/api/v1/home", "/api/v1/settings", "/api/v1/library", "/api/v1/folders/browse", "/api/v1/events"} {
		if c := do("GET", p, "192.168.1.6", nil, nil, true).Code; c != 401 {
			t.Errorf("%s is open to anyone (%d)", p, c)
		}
		if c := do("GET", p, "192.168.1.6", nil, ck, true).Code; c != 200 {
			t.Errorf("%s: %d", p, c)
		}
	}
	bad := map[string]string{"username": "g1gGLe", "password": "wrong"}
	for range 10 {
		do("POST", "/api/v1/auth/login", "192.168.1.9", bad, nil, true)
	}
	if do("POST", "/api/v1/auth/login", "192.168.1.9", acc, nil, true).Code != 429 {
		t.Error("no lock-out after wrong passwords")
	}
	if do("POST", "/api/v1/auth/login", "192.168.1.10", map[string]string{"username": "G1GGLE", "password": "long enough"}, nil, true).Code != 200 {
		t.Error("can't sign in")
	}
	// Saved keys never go to a new address, and automatic mode has to be earned.
	do("PUT", "/api/v1/settings/radarr", "::1", map[string]any{"enabled": true, "url": "http://localhost:7878", "apiKey": "secret-key"}, ck, true)
	if do("PUT", "/api/v1/settings/radarr", "::1", map[string]any{"enabled": true, "url": "http://evil:7878", "apiKey": ""}, ck, true).Code == 200 {
		t.Error("the saved key would go to another address")
	}
	if do("PUT", "/api/v1/settings/convert", "::1", map[string]any{"auto": true}, ck, true).Code == 200 {
		t.Error("automatic mode turned on without trying it first")
	}
	raw, _ := os.ReadFile(filepath.Join(st.Dir(), "shrinkarr.json"))
	if bytes.Contains(raw, []byte("secret-key")) || bytes.Contains(raw, []byte("long enough")) || bytes.Contains(raw, []byte(ck.Value)) {
		t.Error("a secret is saved in plain text")
	}
}

func (r *rig) again() { // let anything that's waiting try now
	r.a.mu.Lock()
	r.a.notified, r.a.retry = map[int]time.Time{}, map[int]time.Time{}
	r.a.mu.Unlock()
	r.a.tidy()
}

// Straight-away deletion still waits until every app has seen the new file.
func TestDeleteStraightAway(t *testing.T) {
	r := newRig(t, ".mkv")
	r.plex.items, r.plex.stale = true, true
	r.a.Radarr().Protect(context.Background())
	r.a.set(func(s *store.Settings) error { s.Review, s.Protect, s.DeleteNow = false, true, true; return nil })
	j := r.convert()
	if j.Stage != store.Done || !j.InPlex || !j.Held || !same(j.Hold, master) || j.Warning == "" {
		t.Fatalf("should wait for Plex: %+v", j)
	}
	r.a.cleanHeld()
	if !same(j.Hold, master) {
		t.Fatal("deleted before Plex had the new file")
	}
	r.plex.stale = false
	r.again()
	if j = r.a.Store.Job(j.ID); j.Held || j.Warning != "" || exists(j.Hold) || !exists(j.Final) {
		t.Fatalf("not deleted: %+v", j)
	}
}

func (r *rig) film2(args ...string) []byte {
	r.t.Helper()
	os.Remove(r.film)
	if o, err := exec.Command(r.a.Tools.FFmpeg, append(append([]string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=s=640x360:r=24:d=5", "-f", "lavfi", "-i", "sine=300:d=5", "-f", "lavfi", "-i", "sine=600:d=5",
		"-c:v", "libx264", "-crf", "30", "-c:a", "ac3"}, args...), r.film)...).CombinedOutput(); err != nil {
		r.t.Fatalf("%v %s", err, o)
	}
	r.scan()
	b, _ := os.ReadFile(r.film)
	return b
}

func TestTidyJob(t *testing.T) {
	r := newRig(t, ".mkv")
	r.arr.lang = "English"
	r.a.Radarr().Protect(context.Background())
	r.a.set(func(s *store.Settings) error {
		s.Review, s.Protect, s.DeleteNow = false, true, true
		s.Rules = media.DefaultRules()
		return nil
	})
	orig := r.film2("-map", "0", "-map", "1", "-map", "2", "-metadata:s:a:0", "language=fre", "-metadata:s:a:1", "language=eng")
	if x := r.a.rows()[0]; x.Action != media.Tidy || x.Tracks != "Removes 1 extra sound track" || len(r.a.candidates()) != 1 {
		t.Fatalf("%+v", x)
	}
	j := r.convert()
	if j.Stage != store.Done || !j.Tidy || j.Foreign || j.Held || same(j.Final, orig) || r.arr.file["releaseGroup"] != "FraMeSToR" {
		t.Fatalf("%+v %v", j, r.arr.file)
	}
	r.scan()
	if x := r.a.rows()[0]; x.Action != media.Leave || len(x.Info.Audio) != 1 || x.Info.Audio[0].Lang != "eng" || x.Info.Codec != "h264" {
		t.Fatalf("%+v", x)
	}
	if r.a.converted() != 0 {
		t.Error("tidying counted towards automatic mode")
	}
	// A foreign film losing its own language keeps its original for the full time.
	r.arr.lang = "French"
	r.film2("-map", "0", "-map", "1", "-map", "2", "-metadata:s:a:0", "language=fre", "-metadata:s:a:1", "language=eng")
	if j = r.convert(); !j.Tidy || !j.Foreign || !j.Held || !exists(j.Hold) || time.Until(j.HoldUntil) < 13*24*time.Hour {
		t.Fatalf("%+v", j)
	}
}

// When a conversion isn't worth it, the extra tracks still go.
func TestConvertBecomesTidy(t *testing.T) {
	r := newRig(t, ".mkv")
	r.a.Radarr().Protect(context.Background())
	r.a.set(func(s *store.Settings) error {
		s.Protect, s.ReviewTidy = true, true
		s.Rules.MinDetail = 101 // nothing can pass
		return nil
	})
	r.film2("-crf", "3", "-map", "0", "-map", "1", "-map", "2", "-metadata:s:a:0", "language=fre", "-metadata:s:a:1", "language=eng")
	if x := r.a.rows()[0]; x.Action != media.Convert {
		t.Fatalf("%+v", x)
	}
	if j := r.convert(); !j.Tidy || j.Stage != store.Review {
		t.Fatalf("%+v", j)
	}
}

func TestMissingEnglish(t *testing.T) {
	r := newRig(t, ".mkv")
	r.plex.items = true
	r.a.set(func(s *store.Settings) error { s.Rules = media.DefaultRules(); return nil })
	r.arr.lang = "English"
	r.film2("-map", "0", "-map", "1", "-metadata:s:a:0", "language=ger")
	x := r.a.rows()[0]
	if x.Action != media.Look || !x.NoEnglish || !x.NoSubs || len(r.a.candidates()) != 0 {
		t.Fatalf("%+v", x)
	}
	searches := func() (n int) {
		for _, c := range r.arr.commands {
			if c == "MoviesSearch" {
				n++
			}
		}
		return
	}
	r.a.findEnglish()
	r.a.findEnglish()
	if searches() != 1 {
		t.Fatalf("asked Radarr %d times", searches())
	}
	// A foreign film is fine as it is, but could do with subtitles.
	r.arr.lang = "German"
	r.scan()
	r.a.Store.Update(func(m *store.Main) error { m.CopyAsks = map[string]store.Ask{}; return nil })
	r.a.findEnglish()
	if x = r.a.rows()[0]; searches() != 1 || x.Action != media.Leave {
		t.Fatalf("%+v", x)
	}
	r.a.fetchSubs()
	r.a.fetchSubs()
	if len(r.plex.got) != 1 || r.plex.got[0] != "/exact" || r.a.rows()[0].NoSubs {
		t.Fatalf("%v %+v", r.plex.got, r.a.rows()[0])
	}
	// Nothing found, or subtitles already there: say so, and don't download.
	for _, c := range []func(){func() { r.plex.noneFound = true }, func() { r.plex.hasSubs = true }} {
		c()
		if note, err := r.a.getSubs(context.Background(), r.a.rows()[0]); err != nil || len(r.plex.got) != 1 || note == "" {
			t.Fatal(note, err)
		}
	}
}

func TestSideSubs(t *testing.T) {
	for n, want := range map[string]bool{"Film (2020).srt": true, "Film (2020).en.srt": true, "film (2020).ENG.sdh.srt": true, "Film (2020).fr.srt": false,
		"Film (2020).en.forced.srt": false, "Film (2020) Extra.srt": false, "Other.srt": false} {
		if sideSubs("/x/Film (2020).mkv", []string{n}) != want {
			t.Error(n)
		}
	}
}

func TestStartNow(t *testing.T) {
	r := newRig(t, ".mkv")
	h := time.Now().Hour()
	call := func(on string) int {
		w := httptest.NewRecorder()
		r.a.hRun(w, httptest.NewRequest("POST", "/api/v1/run", strings.NewReader(`{"on":`+on+`}`)))
		r.a.wg.Wait()
		return w.Code
	}
	r.a.set(func(s *store.Settings) error { s.From, s.To, s.SettleDays = (h+3)%24, (h+4)%24, 0; return nil })
	if call("true") == 200 {
		t.Fatal("started with automatic mode off")
	}
	r.a.set(func(s *store.Settings) error { s.Auto = true; return nil })
	r.a.workOnce()
	if n := len(r.a.jobs(func(*store.Job) bool { return true })); n != 0 {
		t.Fatal("started outside its hours")
	}
	if c := call("true"); c != 200 {
		t.Fatal(c)
	}
	if l := r.a.jobs(func(*store.Job) bool { return true }); len(l) != 1 || l[0].Manual {
		t.Fatalf("didn't start: %+v", l)
	}
	s := r.a.Store.Settings()
	if !onNow(s, time.Now()) || onNow(s, s.RunUntil.Add(2*time.Hour)) || s.RunUntil.Hour() != s.From {
		t.Fatalf("wrong hours: %v", s.RunUntil)
	}
	call("false")
	if onNow(r.a.Store.Settings(), time.Now()) {
		t.Fatal("didn't go back to normal hours")
	}
}

func (r *rig) post(h http.HandlerFunc, what, body string) (out map[string]any) {
	r.t.Helper()
	q := httptest.NewRequest("POST", "/", strings.NewReader(body))
	q.SetPathValue("what", what)
	w := httptest.NewRecorder()
	h(w, q)
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 {
		r.t.Fatalf("%s: %d %v", what, w.Code, out)
	}
	return
}
func (r *rig) act(id int, what string) {
	r.t.Helper()
	q := httptest.NewRequest("POST", "/", strings.NewReader("{}"))
	q.SetPathValue("id", itoa(id))
	q.SetPathValue("action", what)
	w := httptest.NewRecorder()
	r.a.hJobAction(w, q)
	if w.Code != 200 {
		r.t.Fatalf("%s: %d %s", what, w.Code, w.Body)
	}
}
func (r *rig) copies(n int) {
	b, _ := os.ReadFile(r.film)
	for i := range n {
		os.WriteFile(filepath.Join(filepath.Dir(r.film), "Other S01E0"+itoa(i+1)+".mkv"), b, 0o644)
	}
	r.scan()
}
func (r *rig) auto() {
	r.a.set(func(s *store.Settings) error { s.Auto, s.From, s.To = true, 0, 0; return nil })
}

// Stopping or removing something has to stick in automatic mode.
func TestStopSticks(t *testing.T) {
	r := newRig(t, ".mkv")
	r.auto()
	r.plex.transcode = false
	if len(r.a.candidates()) != 1 {
		t.Fatal("nothing to do")
	}
	go func() {
		for range 400 {
			time.Sleep(20 * time.Millisecond)
			r.a.mu.Lock()
			on := r.a.live.Stage != "" && r.a.stopJob != nil
			if on {
				r.a.stopJob()
			}
			r.a.mu.Unlock()
			if on {
				return
			}
		}
	}()
	r.a.workOnce()
	l := r.a.jobs(func(*store.Job) bool { return true })
	if len(l) != 1 || l[0].Note != "Stopped by you" || len(r.a.candidates()) != 0 || len(r.a.problems()) != 0 {
		t.Fatalf("%+v, %d would start", l, len(r.a.candidates()))
	}
	// Asking for it by hand still works, and removing that sticks too.
	r.a.set(func(s *store.Settings) error { s.Paused = true; return nil })
	j, err := r.a.Add(r.film, true)
	if err != nil || j.Tidy {
		t.Fatal(err)
	}
	r.act(j.ID, "discard")
	if len(r.a.candidates()) != 0 {
		t.Fatal("a removed file would be picked again")
	}
}

// When nothing can start, the queue doesn't fill up.
func TestNoFlood(t *testing.T) {
	r := newRig(t, ".mkv")
	r.copies(8)
	r.auto()
	waiting := func() int { return len(r.a.jobs(func(j *store.Job) bool { return j.Stage == store.Waiting })) }
	r.a.set(func(s *store.Settings) error { s.MinFreeGB = 1e8; return nil })
	for range 5 {
		r.a.workOnce()
		r.a.wg.Wait()
	}
	if waiting() != 1 || !strings.Contains(r.a.live.Idle, "free space") {
		t.Fatalf("%d queued, %q", waiting(), r.a.live.Idle)
	}
	r.a.blocked = blocked{}
	r.a.set(func(s *store.Settings) error { s.MinFreeGB = 0; return nil })
	r.plex.down = true
	for range 5 {
		r.a.workOnce()
		r.a.wg.Wait()
	}
	if waiting() > 2 {
		t.Fatalf("%d queued with Plex offline", waiting())
	}
}

func TestBulk(t *testing.T) {
	r := newRig(t, ".mkv")
	r.copies(3)
	r.a.set(func(s *store.Settings) error { s.Paused = true; return nil })
	if n := r.post(r.a.hBulk, "add", `{"show":"todo","dry":true}`); n["count"] != 4.0 || len(r.a.jobs(func(*store.Job) bool { return true })) != 0 {
		t.Fatal(n)
	}
	if n := r.post(r.a.hBulk, "add", `{"show":"todo","app":"radarr","arrId":5,"season":1,"dry":true}`); n["count"] != 3.0 {
		t.Fatal(n)
	}
	r.post(r.a.hBulk, "add", `{"show":"convert"}`)
	if n := r.post(r.a.hBulk, "add", `{"show":"convert"}`); n["count"] != 0.0 {
		t.Fatal("added twice")
	}
	l := r.a.jobs(func(*store.Job) bool { return true })
	last := l[len(l)-1].ID
	r.act(last, "next")
	l = r.a.jobs(func(*store.Job) bool { return true })
	inOrder(l)
	if len(l) != 4 || l[0].ID != last {
		t.Fatalf("%d jobs, first is %d not %d", len(l), l[0].ID, last)
	}
	if n := r.post(r.a.hBulk, "clear", `{}`); n["count"] != 4.0 || len(r.a.candidates()) != 4 {
		t.Fatal(n)
	}
	// OK all swaps everything that's waiting for one.
	r.a.Radarr().Protect(context.Background())
	r.a.set(func(s *store.Settings) error { s.Paused, s.Protect = false, true; return nil })
	j := r.convert()
	if j.Stage != store.Review || j.Finished == nil || !j.Clips || !exists(filepath.Join(r.a.picDir(j.ID), "after.mp4")) || j.Spent <= 0 {
		t.Fatalf("%+v", j)
	}
	r.post(r.a.hBulk, "approve", `{}`)
	r.a.wg.Wait()
	if j = r.a.Store.Job(j.ID); j.Stage != store.Done || exists(r.a.picDir(j.ID)) || len(j.Info.Audio) != 0 || j.Info.Duration == 0 {
		t.Fatalf("%+v", j)
	}
}

func TestProblems(t *testing.T) {
	r := newRig(t, ".mkv")
	r.a.set(func(s *store.Settings) error { s.Paused = true; return nil })
	fail := func() *store.Job {
		j, err := r.a.Add(r.film, true)
		if err != nil {
			t.Fatal(err)
		}
		r.a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Stage, x.Note, x.Ended = store.Failed, "It broke", time.Now() })
		r.a.mark(j, failedText+"it broke", true)
		return j
	}
	fail()
	j := fail()
	if l := r.a.problems(); len(l) != 1 || l[0].ID != j.ID || len(r.a.candidates()) != 0 {
		t.Fatalf("%+v", l)
	}
	if n := r.post(r.a.hBulk, "retry", `{}`); n["count"] != 1.0 || len(r.a.problems()) != 0 {
		t.Fatal(n)
	}
	r.post(r.a.hBulk, "clear", `{}`)
	fail()
	r.post(r.a.hBulk, "dismiss", `{}`)
	if len(r.a.problems()) != 0 || len(r.a.candidates()) != 0 || r.a.rows()[0].Action != media.Leave {
		t.Fatalf("%+v", r.a.rows()[0])
	}
}

func TestSummaryAndTimeLeft(t *testing.T) {
	r := newRig(t, ".mkv")
	now := time.Now()
	r.a.Store.UpdateJobs(func(d *store.Jobs) {
		for i := 1; i <= 3; i++ {
			d.List = append(d.List, &store.Job{ID: i, Stage: store.Done, Ended: now.Add(-time.Hour), Size: 10e9, NewSize: 4e9, Spent: 1000, Tidy: i == 3, Info: media.Info{Duration: 2000}})
		}
	})
	if s := r.a.summaryText(now.Add(-24 * time.Hour)); !strings.HasPrefix(s, "2 shrunk and 1 tidied, saving 18.0 GB.") {
		t.Error(s)
	}
	todo := []Row{{Verdict: media.Verdict{Action: media.Convert}, File: store.File{Info: media.Info{Duration: 6000}}}, {Verdict: media.Verdict{Action: media.Tidy}, File: store.File{Size: 5e9}}}
	if e := r.a.eta(todo); e != 3500 {
		t.Error(e)
	}
	day := time.Date(2026, 12, 28, 9, 5, 0, 0, time.Local)
	r.a.set(func(s *store.Settings) error { s.Discord.Enabled = true; return nil })
	stamp := func() (x time.Time) { r.a.Store.Read(func(m *store.Main) { x = m.LastSummary }); return }
	r.a.summary(day.Add(-10 * time.Minute))
	if !stamp().IsZero() {
		t.Error("too early")
	}
	r.a.summary(day)
	r.a.summary(day.Add(time.Hour))
	if !stamp().Equal(day) {
		t.Error("not once a day")
	}
}

// An update asked for in the middle of a file waits, and nothing new starts.
func TestUpdateWaits(t *testing.T) {
	r := newRig(t, ".mkv")
	r.a.setLive(func(l *Live) { l.JobID = 7 })
	if n := r.post(r.a.hInstallUpdate, "", `{}`); n["soon"] != true || !r.a.updateInfo().Soon {
		t.Fatal(n)
	}
	r.post(r.a.hInstallUpdate, "", `{"cancel":true}`)
	if r.a.updateInfo().Soon {
		t.Fatal("still waiting")
	}
}

// Radarr saying no: say why, keep the original, and don't nag for ever.
func TestArrRefuses(t *testing.T) {
	r := newRig(t, ".mkv")
	r.plex.items, r.plex.hasSubs = true, true // a downloaded subtitle comes with a score in quotes
	r.a.Radarr().Protect(context.Background())
	r.a.set(func(s *store.Settings) error { s.Review, s.Protect, s.DeleteNow = false, true, true; return nil })
	r.arr.refuses = "Not an upgrade."
	j := r.convert()
	if !j.Held || j.Warning != "Radarr won't list the new file: Not an upgrade" {
		t.Fatalf("%+v", j)
	}
	r.act(j.ID, "delete-original")
	r.a.Store.UpdateJob(j.ID, func(x *store.Job) { x.Ended = time.Now().Add(-25 * time.Hour) })
	r.again()
	if j = r.a.Store.Job(j.ID); j.Notify || len(r.a.problems()) != 0 {
		t.Fatalf("still nagging: %+v", j)
	}
	// A file Radarr never listed has nothing to wait for.
	r2 := newRig(t, ".mkv")
	r2.a.Radarr().Protect(context.Background())
	r2.a.set(func(s *store.Settings) error { s.Review, s.Protect, s.DeleteNow = false, true, true; return nil })
	r2.arr.refuses, r2.arr.file = "Unknown", nil
	if j := r2.convert(); j.Held || j.Warning != "" {
		t.Fatalf("%+v", j)
	}
}
