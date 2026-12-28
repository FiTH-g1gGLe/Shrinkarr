package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeArr behaves like Radarr: it notices a changed file on a rescan, drops
// files that vanished, and keeps custom formats and profile scores.
type fakeArr struct {
	mu       sync.Mutex
	srv      *httptest.Server
	dir      string // the film's folder
	file     map[string]any
	formats  []map[string]any
	profiles []map[string]any
	busy     bool
	rescans  int
	noEditor bool
}

func newFakeArr(t *testing.T, dir string) *fakeArr {
	f := &fakeArr{dir: dir, profiles: []map[string]any{{"id": 1.0, "name": "HD", "formatItems": []any{}}, {"id": 2.0, "name": "Any", "formatItems": []any{}}}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	f.rescan()
	return f
}

func (f *fakeArr) rescan() {
	m, _ := filepath.Glob(filepath.Join(f.dir, "*.m*"))
	if len(m) == 0 {
		f.file = nil
		return
	}
	st, _ := os.Stat(m[0])
	if f.file != nil && f.file["path"] == m[0] {
		f.file["size"] = float64(st.Size())
		return
	}
	f.file = map[string]any{"id": 9.0, "path": m[0], "size": float64(st.Size()), "releaseGroup": "FraMeSToR"}
}

func (f *fakeArr) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-Api-Key") != "key" {
		w.WriteHeader(401)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	out := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
	p := strings.TrimPrefix(r.URL.Path, "/api/v3")
	switch {
	case p == "/system/status":
		out(map[string]any{"version": "6.0", "appName": "Radarr"})
	case p == "/rootfolder":
		out([]any{map[string]any{"path": filepath.Dir(f.dir)}})
	case p == "/movie":
		out([]any{map[string]any{"id": 5, "title": "Test Film", "year": 2020, "path": f.dir, "images": []any{map[string]any{"coverType": "poster", "remoteUrl": "https://image.tmdb.org/t/p/original/x.jpg"}}}})
	case p == "/queue":
		rec := []any{}
		if f.busy {
			rec = append(rec, map[string]any{"movieId": 5})
		}
		out(map[string]any{"records": rec})
	case p == "/moviefile" && r.Method == "GET":
		if f.file == nil {
			out([]any{})
		} else {
			out([]any{f.file})
		}
	case p == "/moviefile/editor":
		if f.noEditor {
			w.WriteHeader(404)
			return
		}
		f.file["releaseGroup"] = body["releaseGroup"]
		out(map[string]any{})
	case p == "/moviefile/9":
		if r.Method == "PUT" {
			f.file["releaseGroup"] = body["releaseGroup"]
		}
		out(f.file)
	case p == "/command":
		f.rescans++
		f.rescan()
		out(map[string]any{"id": 1, "status": "completed"})
	case p == "/customformat" && r.Method == "GET":
		out(append([]map[string]any{}, f.formats...))
	case p == "/customformat":
		body["id"] = 77.0
		f.formats = append(f.formats, body)
		for _, x := range f.profiles { // new formats appear in profiles at 0
			x["formatItems"] = append(x["formatItems"].([]any), map[string]any{"format": 77.0, "name": body["name"], "score": 0.0})
		}
		out(body)
	case strings.HasPrefix(p, "/customformat/"):
		f.formats = nil
		out(map[string]any{})
	case p == "/qualityprofile":
		out(f.profiles)
	case strings.HasPrefix(p, "/qualityprofile/"):
		n, _ := strconv.Atoi(p[len("/qualityprofile/"):])
		f.profiles[n-1] = body
		out(body)
	default:
		w.WriteHeader(404)
	}
}

type fakePlex struct {
	mu        sync.Mutex
	srv       *httptest.Server
	root      string
	watching  string
	transcode bool
	down      bool
	scans     []string
}

func newFakePlex(t *testing.T, root string) *fakePlex {
	f := &fakePlex{root: root}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			w.WriteHeader(503)
			return
		}
		mc := map[string]any{}
		switch {
		case r.URL.Path == "/status/sessions" && f.watching != "":
			d := "directplay"
			if f.transcode {
				d = "transcode"
			}
			mc["Metadata"] = []any{map[string]any{"title": "Something", "Media": []any{map[string]any{"Part": []any{map[string]any{"file": f.watching}}}}, "TranscodeSession": map[string]any{"videoDecision": d}}}
		case r.URL.Path == "/library/sections":
			mc["Directory"] = []any{map[string]any{"key": "1", "type": "movie", "title": "Films", "Location": []any{map[string]any{"path": f.root}}}}
		case strings.HasSuffix(r.URL.Path, "/refresh"):
			f.scans = append(f.scans, r.URL.Query().Get("path"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": mc})
	}))
	t.Cleanup(f.srv.Close)
	return f
}
