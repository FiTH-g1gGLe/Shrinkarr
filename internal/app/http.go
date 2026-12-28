package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

const sessionCookie = "shrinkarr_session"

func (a *App) Handler(static fs.FS) http.Handler {
	mux := http.NewServeMux()
	pub := func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) }
	own := func(p string, h http.HandlerFunc) { mux.HandleFunc(p, a.owner(h)) }

	pub("GET /api/v1/status", a.hStatus)
	pub("POST /api/v1/setup/account", a.limited(a.hAccount))
	pub("POST /api/v1/auth/login", a.limited(a.hLogin))
	pub("POST /api/v1/auth/plex/pin", a.limited(a.hPlexPin))
	pub("POST /api/v1/auth/plex/check", a.hPlexLogin)
	pub("POST /api/v1/auth/logout", a.hLogout)

	own("GET /api/v1/home", a.hHome)
	own("GET /api/v1/library", a.hLibrary)
	own("GET /api/v1/file", a.hFile)
	own("POST /api/v1/file/never", a.hNever)
	own("POST /api/v1/file/find", a.hFind)
	own("POST /api/v1/scan", a.hScan)
	own("DELETE /api/v1/scan", a.hScanStop)
	own("GET /api/v1/jobs", a.hJobs)
	own("POST /api/v1/jobs", a.hAddJob)
	own("GET /api/v1/jobs/{id}", a.hJob)
	own("GET /api/v1/jobs/{id}/picture/{name}", a.hPicture)
	own("POST /api/v1/jobs/{id}/{action}", a.hJobAction)
	own("POST /api/v1/pause", a.hPause)
	own("POST /api/v1/bulk/{what}", a.hBulk)
	own("POST /api/v1/run", a.hRun)
	own("GET /api/v1/settings", a.hSettings)
	own("PUT /api/v1/settings/{part}", a.hSave)
	own("POST /api/v1/settings/{app}/test", a.hTest)
	own("GET /api/v1/settings/detect/{app}", a.hDetect)
	own("POST /api/v1/settings/plex/link", a.hPlexLink)
	own("GET /api/v1/settings/plex/servers", a.hPlexServers)
	own("POST /api/v1/settings/plex/server", a.hPlexServer)
	own("GET /api/v1/folders/suggest", a.hSuggest)
	own("GET /api/v1/folders/browse", a.hBrowse)
	own("GET /api/v1/protection", a.hProtection)
	own("POST /api/v1/protection", a.hProtect)
	own("POST /api/v1/settings/complete", a.hComplete)
	own("GET /api/v1/health", a.hHealth)
	own("GET /api/v1/events", a.hEvents)
	own("GET /api/v1/system/background", a.hBackground)
	own("POST /api/v1/system/background", a.hBackgroundSet)
	own("GET /api/v1/update", a.hUpdate)
	own("POST /api/v1/update/install", a.hInstallUpdate)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { writeErr(w, 404, "Unknown API address.") })

	stamp := Version + "-" + strconv.FormatInt(time.Now().Unix(), 36)
	files := http.FileServer(http.FS(static))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if p := strings.TrimPrefix(r.URL.Path, "/"); p != "" {
			if st, err := fs.Stat(static, p); err == nil && !st.IsDir() {
				w.Header().Set("Cache-Control", "no-cache")
				files.ServeHTTP(w, r)
				return
			}
		}
		b, err := fs.ReadFile(static, "index.html")
		if err != nil {
			http.Error(w, "web UI missing", 500)
			return
		}
		html := strings.NewReplacer(`.css"`, `.css?v=`+stamp+`"`, `.js" defer>`, `.js?v=`+stamp+`" defer>`).Replace(string(b))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(html))
	})
	return a.secure(mux)
}

func (a *App) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				a.logf("panic on %s: %v", r.URL.Path, rec)
				writeErr(w, 500, "Something went wrong inside Shrinkarr. Check the log.")
			}
		}()
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https://image.tmdb.org https://artworks.thetvdb.com data:; style-src 'self' 'unsafe-inline'; connect-src 'self'")
		// Other websites can't add this header, so it proves the call came from our own pages.
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Shrinkarr") != "1" {
			writeErr(w, 403, "Request blocked (missing X-Shrinkarr header).")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *App) limited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.limiter.Allow(clientIP(r)) {
			writeErr(w, 429, "Too many tries. Wait a minute and try again.")
			return
		}
		h(w, r)
	}
}

func hashToken(t string) string { s := sha256.Sum256([]byte(t)); return hex.EncodeToString(s[:]) }

func (a *App) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	h, ok := hashToken(c.Value), false
	a.Store.Read(func(m *store.Main) {
		for _, s := range m.Sessions {
			ok = ok || s.Token == h && time.Now().Before(s.Expires)
		}
	})
	return ok
}

func (a *App) owner(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.signedIn(r) {
			writeErr(w, 401, "Please sign in.")
			return
		}
		h(w, r)
	}
}

func (a *App) startSession(w http.ResponseWriter, r *http.Request) error {
	tok, exp := store.RandomToken(32), time.Now().Add(60*24*time.Hour)
	if err := a.Store.Update(func(m *store.Main) error {
		keep := []store.Session{}
		for _, s := range m.Sessions {
			if time.Now().Before(s.Expires) {
				keep = append(keep, s)
			}
		}
		m.Sessions = append(keep, store.Session{Token: hashToken(tok), Expires: exp})
		return nil
	}); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: tok, Path: "/", Expires: exp, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")})
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
func fail(w http.ResponseWriter, err error) {
	var ue *UserError
	if errors.As(err, &ue) {
		writeErr(w, 400, ue.Msg)
		return
	}
	writeErr(w, 502, sentence(err.Error()))
}
func ok(w http.ResponseWriter) { writeJSON(w, 200, map[string]bool{"ok": true}) }

func readJSON(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v); err != nil {
		return userErr("Couldn't read that request.")
	}
	return nil
}
