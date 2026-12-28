package app

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/arr"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/media"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/notify"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/plex"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/sab"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

func (a *App) set(fn func(*store.Settings) error) error {
	return a.Store.Update(func(m *store.Main) error {
		c := m.Settings
		if err := fn(&c); err != nil {
			return err
		}
		m.Settings = c
		return nil
	})
}

// ---------- account ----------

func (a *App) hStatus(w http.ResponseWriter, r *http.Request) {
	s := a.Store.Settings()
	out := map[string]any{"version": Version, "hasAccount": s.PasswordHash != "", "setupComplete": s.SetupComplete, "accent": s.Accent, "theme": s.Theme,
		"plexSignIn": s.Plex.AccountID != 0, "signedIn": a.signedIn(r)}
	if a.signedIn(r) {
		out["username"] = s.Username
	}
	writeJSON(w, 200, out)
}

// hAccount makes the one owner account. It only works once, and only from
// this computer or the home network.
func (a *App) hAccount(w http.ResponseWriter, r *http.Request) {
	ip := net.ParseIP(clientIP(r))
	if ip == nil || !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
		writeErr(w, 403, "Set Shrinkarr up from your home network.")
		return
	}
	var b struct{ Username, Password string }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	b.Username = strings.TrimSpace(b.Username)
	if err := validUsername(b.Username); err != nil {
		fail(w, err)
		return
	}
	if err := validPassword(b.Password); err != nil {
		fail(w, err)
		return
	}
	h, err := hashPassword(b.Password)
	if err != nil {
		fail(w, err)
		return
	}
	if err := a.set(func(s *store.Settings) error {
		if s.PasswordHash != "" {
			return userErr("Shrinkarr already has an owner. Sign in instead.")
		}
		s.Username, s.PasswordHash = b.Username, h
		return nil
	}); err != nil {
		fail(w, err)
		return
	}
	if err := a.startSession(w, r); err != nil {
		fail(w, err)
		return
	}
	ok(w)
}

func (a *App) hLogin(w http.ResponseWriter, r *http.Request) {
	var b struct{ Username, Password string }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	if a.login.Blocked(clientIP(r)) {
		writeErr(w, 429, "Too many wrong passwords. Wait 15 minutes and try again.")
		return
	}
	s := a.Store.Settings()
	hash := s.PasswordHash
	if hash == "" {
		hash = dummyHash
	}
	if good := checkPassword(hash, b.Password); !good || s.PasswordHash == "" || !strings.EqualFold(strings.TrimSpace(b.Username), s.Username) {
		a.login.Allow(clientIP(r))
		writeErr(w, 401, "That username and password don't match.")
		return
	}
	if err := a.startSession(w, r); err != nil {
		fail(w, err)
		return
	}
	ok(w)
}

func (a *App) hLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		h := hashToken(c.Value)
		_ = a.Store.Update(func(m *store.Main) error {
			keep := []store.Session{}
			for _, s := range m.Sessions {
				if s.Token != h {
					keep = append(keep, s)
				}
			}
			m.Sessions = keep
			return nil
		})
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true})
	ok(w)
}

func (a *App) plexClient(tok string) *plex.Client {
	return &plex.Client{ClientID: a.Store.Settings().ClientID, Token: tok}
}

func (a *App) hPlexPin(w http.ResponseWriter, r *http.Request) {
	c := a.plexClient("")
	p, err := c.CreatePin(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	a.mu.Lock()
	for id, t := range a.pins {
		if time.Since(t) > 15*time.Minute {
			delete(a.pins, id)
		}
	}
	a.pins[p.ID] = time.Now()
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{"id": p.ID, "url": c.AuthURL(p.Code, "")})
}

// pinToken returns the Plex token once the person has approved the sign-in.
func (a *App) pinToken(r *http.Request) (string, error) {
	var b struct{ ID int }
	if err := readJSON(r, &b); err != nil {
		return "", err
	}
	a.mu.Lock()
	_, known := a.pins[b.ID]
	a.mu.Unlock()
	if !known {
		return "", userErr("That Plex sign-in has expired. Try again.")
	}
	p, err := a.plexClient("").CheckPin(r.Context(), b.ID)
	if err != nil {
		return "", err
	}
	if p.AuthToken != "" {
		a.mu.Lock()
		delete(a.pins, b.ID)
		a.mu.Unlock()
	}
	return p.AuthToken, nil
}

// hPlexLogin signs the owner in with the Plex account linked in Settings.
func (a *App) hPlexLogin(w http.ResponseWriter, r *http.Request) {
	tok, err := a.pinToken(r)
	if err != nil {
		fail(w, err)
		return
	}
	if tok == "" {
		writeJSON(w, 200, map[string]bool{"done": false})
		return
	}
	acc, err := a.plexClient(tok).Account(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	if want := a.Store.Settings().Plex.AccountID; want == 0 || acc.ID != want {
		writeErr(w, 403, "Only the owner's Plex account can sign in here.")
		return
	}
	if err := a.startSession(w, r); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"done": true})
}

func (a *App) hPlexLink(w http.ResponseWriter, r *http.Request) {
	tok, err := a.pinToken(r)
	if err != nil {
		fail(w, err)
		return
	}
	if tok == "" {
		writeJSON(w, 200, map[string]bool{"done": false})
		return
	}
	acc, err := a.plexClient(tok).Account(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	if err := a.set(func(s *store.Settings) error {
		s.Plex = store.Plex{Token: store.Secret(tok), AccountID: acc.ID}
		return nil
	}); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"done": true})
}

func (a *App) hPlexServers(w http.ResponseWriter, r *http.Request) {
	l, err := a.plexClient(string(a.Store.Settings().Plex.Token)).Servers(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	out := []map[string]string{}
	for _, s := range l {
		if s.Owned {
			out = append(out, map[string]string{"name": s.Name, "machineId": s.ClientIdentifier})
		}
	}
	writeJSON(w, 200, out)
}

func (a *App) hPlexServer(w http.ResponseWriter, r *http.Request) {
	var b struct{ MachineID string }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	s := a.Store.Settings()
	l, err := a.plexClient(string(s.Plex.Token)).Servers(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	for _, x := range l {
		if x.ClientIdentifier != b.MachineID || !x.Owned {
			continue
		}
		tok := x.AccessToken
		if tok == "" {
			tok = string(s.Plex.Token)
		}
		// On the same computer the plain local address is simplest and fastest.
		addr := ""
		local := &plex.Server{URL: "http://127.0.0.1:32400", ClientID: s.ClientID, Token: tok}
		if _, err := local.Sessions(r.Context()); err == nil {
			addr = local.URL
		} else if addr, err = a.plexClient(tok).BestConnection(r.Context(), x); err != nil {
			fail(w, err)
			return
		}
		if err := a.set(func(s *store.Settings) error {
			s.Plex.ServerName, s.Plex.MachineID, s.Plex.URL, s.Plex.Token = x.Name, x.ClientIdentifier, addr, store.Secret(tok)
			return nil
		}); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"serverName": x.Name})
		return
	}
	fail(w, userErr("That server isn't on your Plex account."))
}

// ---------- home, library, jobs ----------

func (a *App) hHome(w http.ResponseWriter, r *http.Request) {
	type sum struct {
		Count int   `json:"count"`
		Size  int64 `json:"size"`
	}
	acts := map[string]*sum{media.Convert: {}, media.Leave: {}, media.Look: {}, media.Tidy: {}}
	kinds := map[string]*sum{}
	var total, could int64
	rows := a.rows()
	noDolby, noEnglish, noSubs := 0, 0, 0
	for _, x := range rows {
		total += x.Size
		could += x.Saving
		acts[x.Action].Count++
		acts[x.Action].Size += x.Size
		if x.NeedsDolby {
			noDolby++
		}
		if x.NoEnglish {
			noEnglish++
		}
		if x.NoSubs {
			noSubs++
		}
		k := strings.TrimSpace(x.Res + " " + x.Codec)
		if x.Res == "" {
			k = "Can't be read"
		}
		if kinds[k] == nil {
			kinds[k] = &sum{}
		}
		kinds[k].Count++
		kinds[k].Size += x.Size
	}
	type kind struct {
		Name string `json:"name"`
		sum
	}
	ks := []kind{}
	for n, s := range kinds {
		ks = append(ks, kind{n, *s})
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].Size > ks[j].Size })
	var saved, held int64
	done, review, warn := 0, 0, 0
	var secs, vid float64
	for _, j := range a.jobs(func(*store.Job) bool { return true }) {
		if j.Stage == store.Done {
			saved += j.Size - j.NewSize
			done++
			secs += j.Seconds
			vid += j.Info.Duration
		}
		if j.Held {
			held += j.Size
		}
		if j.Stage == store.Review && !j.Approved {
			review++
		}
		if j.Warning != "" && (j.Notify || j.Held) {
			warn++
		}
	}
	s := a.Store.Settings()
	early := s.Auto && !inWindow(time.Now().Hour(), s.From, s.To)
	next := a.candidates()
	n, eta := len(next), a.eta(append(a.queuedRows(), next...))
	if n > 6 {
		next = next[:6]
	}
	if next == nil {
		next = []Row{}
	}
	a.mu.Lock()
	live, scan := a.live, a.scan
	a.mu.Unlock()
	out := map[string]any{"files": len(rows), "total": total, "could": could, "actions": acts, "kinds": ks, "noDolby": noDolby, "noEnglish": noEnglish, "noSubs": noSubs, "saved": saved, "held": held,
		"done": done, "review": review, "warnings": warn, "next": next, "nextCount": n, "live": live, "scan": scan, "paused": s.Paused, "auto": s.Auto,
		"canStart": early && !onNow(s, time.Now()), "startedEarly": early && onNow(s, time.Now()), "from": s.From,
		"problems": len(a.problems()), "eta": eta, "hoursADay": hoursADay(s), "queued": len(a.jobs(func(j *store.Job) bool { return j.Stage == store.Waiting }))}
	if live.JobID != 0 {
		out["job"] = a.Store.Job(live.JobID)
	}
	if secs > 0 {
		out["speed"] = vid / secs
	}
	a.Store.Read(func(m *store.Main) { out["lastScan"] = m.LastScan })
	writeJSON(w, 200, out)
}

func (a *App) hLibrary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	by := q.Get("sort")
	p := Pick{Show: q.Get("show"), Q: q.Get("q"), Type: q.Get("type"), Season: -1}
	out := []Row{}
	for _, x := range a.rows() {
		if p.match(x) {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		switch by {
		case "name":
			if c := strings.Compare(strings.ToLower(x.Name+x.Label), strings.ToLower(y.Name+y.Label)); c != 0 {
				return c < 0
			}
		case "size":
			if x.Size != y.Size {
				return x.Size > y.Size
			}
		default:
			if x.Saving != y.Saving {
				return x.Saving > y.Saving
			}
		}
		return x.Path < y.Path
	})
	const per = 40
	page, _ := strconv.Atoi(q.Get("page"))
	pages := (len(out) + per - 1) / per
	page = max(0, min(page, pages-1))
	writeJSON(w, 200, map[string]any{"total": len(out), "page": page, "pages": pages, "rows": out[min(page*per, len(out)):min((page+1)*per, len(out))]})
}

func (a *App) hFile(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	for _, x := range a.rows() {
		if x.Path == p {
			writeJSON(w, 200, x)
			return
		}
	}
	writeErr(w, 404, "That file isn't in the library any more.")
}

func (a *App) hNever(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Path string
		On   bool
	}
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	if err := a.Store.Update(func(m *store.Main) error {
		if b.On {
			m.Marks[b.Path] = store.Mark{Never: true}
		} else {
			delete(m.Marks, b.Path)
		}
		return nil
	}); err != nil {
		fail(w, err)
		return
	}
	ok(w)
}

// hFind asks for what a file is missing: subtitles, or a copy with English sound.
func (a *App) hFind(w http.ResponseWriter, r *http.Request) {
	var b struct{ Path, What string }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	x, err := a.findRow(b.Path)
	if err != nil {
		fail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	note := ""
	switch b.What {
	case "subs":
		note, err = a.getSubs(ctx, x)
	case "copy":
		note, err = a.askCopy(ctx, x)
	default:
		err = userErr("Unknown request.")
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"note": note})
}

func (a *App) hScan(w http.ResponseWriter, r *http.Request) {
	if err := a.StartScan(); err != nil {
		fail(w, err)
		return
	}
	ok(w)
}
func (a *App) hScanStop(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	if a.stopScan != nil {
		a.stopScan()
	}
	a.mu.Unlock()
	ok(w)
}

func (a *App) hJobs(w http.ResponseWriter, r *http.Request) {
	show := r.URL.Query().Get("show")
	var l []store.Job
	more := 0
	switch show {
	case "problems":
		l = a.problems()
	case "history":
		l = a.jobs(func(j *store.Job) bool { return !j.Open() })
		sort.SliceStable(l, func(i, k int) bool { return l[i].Ended.After(l[k].Ended) })
		if len(l) > 300 {
			l = l[:300]
		}
	default: // what's running, then what needs an OK, then the rest in order
		review := a.jobs(func(j *store.Job) bool { return j.Stage == store.Review })
		waiting := a.jobs(func(j *store.Job) bool { return j.Stage == store.Waiting })
		inOrder(waiting)
		l = a.jobs(func(j *store.Job) bool { return j.Open() && j.Stage != store.Review && j.Stage != store.Waiting })
		for _, x := range [][]store.Job{review, waiting} {
			if len(x) > 50 {
				more += len(x) - 50
				x = x[:50]
			}
			l = append(l, x...)
		}
	}
	if l == nil {
		l = []store.Job{}
	}
	a.mu.Lock()
	live := a.live
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{"jobs": l, "more": more, "review": a.reviewCount(), "waiting": len(a.jobs(func(j *store.Job) bool { return j.Stage == store.Waiting })),
		"problems": len(a.problems()), "live": live, "paused": a.Store.Settings().Paused})
}

func (a *App) hAddJob(w http.ResponseWriter, r *http.Request) {
	var b struct{ Path string }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	j, err := a.Add(b.Path, true)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, j)
}

func jobID(r *http.Request) int { n, _ := strconv.Atoi(r.PathValue("id")); return n }

func (a *App) hJob(w http.ResponseWriter, r *http.Request) {
	j := a.Store.Job(jobID(r))
	if j == nil {
		writeErr(w, 404, "That job isn't there any more.")
		return
	}
	writeJSON(w, 200, j)
}

var picName = regexp.MustCompile(`^(before|after)(\d\.jpg|\.mp4)$`)

func (a *App) hPicture(w http.ResponseWriter, r *http.Request) {
	n := r.PathValue("name")
	if !picName.MatchString(n) {
		writeErr(w, 404, "No such picture.")
		return
	}
	http.ServeFile(w, r, filepath.Join(a.picDir(jobID(r)), n))
}

func (a *App) hJobAction(w http.ResponseWriter, r *http.Request) {
	id := jobID(r)
	j := a.Store.Job(id)
	if j == nil {
		writeErr(w, 404, "That job isn't there any more.")
		return
	}
	var err error
	switch r.PathValue("action") {
	case "approve":
		if j.Stage != store.Review {
			err = userErr("This one isn't waiting for an OK.")
			break
		}
		if err = a.Store.UpdateJob(id, func(x *store.Job) { x.Approved = true }); err == nil {
			a.mu.Lock()
			delete(a.retry, id)
			a.mu.Unlock()
			a.trySwap(id)
			if n := a.Store.Job(id); n.Stage == store.Review && n.Note != "" {
				writeJSON(w, 200, map[string]any{"ok": true, "waiting": n.Note})
				return
			}
			if n := a.Store.Job(id); n.Stage == store.Failed {
				err = userErr(n.Note)
			}
		}
	case "discard": // keep the original as it is
		a.swapMu.Lock()
		j = a.Store.Job(id)
		if j.Stage != store.Review && j.Stage != store.Waiting {
			err = userErr("This can't be removed right now.")
		} else {
			a.dropWork(j)
			a.dropPics(id)
			why := "You kept the original"
			if j.Stage == store.Waiting {
				why = "You took this out of the queue"
			}
			a.mark(j, why, true)
			err = a.Store.UpdateJob(id, func(x *store.Job) { x.Stage, x.Note, x.Ended = store.Left, why, time.Now(); slim(x) })
		}
		a.swapMu.Unlock()
	case "stop":
		a.mu.Lock()
		if a.live.JobID == id && a.stopJob != nil {
			a.stopJob()
		} else {
			err = userErr("That isn't running.")
		}
		a.mu.Unlock()
		a.hold.Pause(false)
	case "undo":
		err = a.Undo(id)
	case "next":
		if j.Stage != store.Waiting {
			err = userErr("That isn't waiting.")
			break
		}
		err = a.Store.UpdateJob(id, func(x *store.Job) { x.Front, x.Manual = time.Now(), true })
		a.mu.Lock()
		delete(a.retry, id)
		a.mu.Unlock()
		a.poke()
	case "dismiss":
		a.dismiss(j.Path)
	case "retry":
		if j.Open() || j.Stage == store.Done {
			err = userErr("There's nothing to retry.")
			break
		}
		_ = a.Store.Update(func(m *store.Main) error { delete(m.Marks, j.Path); return nil })
		var n *store.Job
		if n, err = a.Add(j.Path, true); err == nil {
			writeJSON(w, 200, n)
			return
		}
	case "delete-original":
		a.swapMu.Lock()
		if j = a.Store.Job(id); j.Stage != store.Done || !j.Held {
			err = userErr("The original has already gone.")
		} else if !exists(j.Final) {
			err = userErr("The new file isn't where it should be, so the original is being kept to be safe.")
		} else {
			err = a.dropHeld(j)
		}
		a.swapMu.Unlock()
	default:
		err = userErr("Unknown action.")
	}
	if err != nil {
		fail(w, err)
		return
	}
	ok(w)
}

func (a *App) hPause(w http.ResponseWriter, r *http.Request) {
	var b struct{ On bool }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	if err := a.set(func(s *store.Settings) error { s.Paused = b.On; return nil }); err != nil {
		fail(w, err)
		return
	}
	a.watch()
	if !b.On {
		a.poke()
	}
	ok(w)
}

// ---------- settings ----------

func (a *App) hSettings(w http.ResponseWriter, r *http.Request) {
	s := a.Store.Settings()
	app := func(x store.Arr) map[string]any {
		return map[string]any{"enabled": x.Enabled, "url": x.URL, "hasKey": x.APIKey != "", "keyHint": x.APIKey.Masked()}
	}
	a.mu.Lock()
	intel := a.intel
	a.mu.Unlock()
	n := a.converted()
	writeJSON(w, 200, map[string]any{"username": s.Username, "accent": s.Accent, "theme": s.Theme, "folders": s.Folders, "rules": s.Rules, "method": s.Method, "auto": s.Auto,
		"review": s.Review, "from": s.From, "to": s.To, "pauseFor": s.PauseFor, "settleDays": s.SettleDays, "holdDays": s.HoldDays, "holdCapGB": s.HoldCapGB, "minFreeGB": s.MinFreeGB,
		"radarr": app(s.Radarr), "sonarr": app(s.Sonarr), "sabnzbd": app(s.SABnzbd), "protect": s.Protect, "intel": intel, "doneCount": n,
		"englishOnly": s.EnglishOnly, "deleteNow": s.DeleteNow, "reviewTidy": s.ReviewTidy, "fetchSubs": s.FetchSubs, "findEnglish": s.FindEnglish,
		"discord": map[string]any{"enabled": s.Discord.Enabled, "every": s.Discord.Every, "hasWebhook": s.Discord.WebhookURL != "", "hint": s.Discord.WebhookURL.Masked()},
		"plex":    map[string]any{"linked": s.Plex.AccountID != 0, "serverName": s.Plex.ServerName, "url": s.Plex.URL}})
}

const autoNeeds = 3

// converted counts real conversions: tidied files say nothing about picture quality.
func (a *App) converted() int {
	return len(a.jobs(func(j *store.Job) bool { return j.Stage == store.Done && !j.Tidy }))
}

func (a *App) hSave(w http.ResponseWriter, r *http.Request) {
	var err error
	switch part := r.PathValue("part"); part {
	case "look":
		var b struct{ Accent, Theme string }
		if err = readJSON(r, &b); err != nil {
			break
		}
		if !strings.Contains(" violet blue teal green yellow coral red pink ", " "+b.Accent+" ") || b.Theme != "navy" && b.Theme != "black" {
			err = userErr("Unknown colour.")
			break
		}
		err = a.set(func(s *store.Settings) error { s.Accent, s.Theme = b.Accent, b.Theme; return nil })
	case "password":
		var b struct{ Old, New string }
		if err = readJSON(r, &b); err != nil {
			break
		}
		if a.login.Blocked(clientIP(r)) {
			err = userErr("Too many wrong passwords. Wait 15 minutes and try again.")
			break
		}
		if !checkPassword(a.Store.Settings().PasswordHash, b.Old) {
			a.login.Allow(clientIP(r))
			err = userErr("Your current password isn't right.")
			break
		}
		if err = validPassword(b.New); err != nil {
			break
		}
		var h string
		if h, err = hashPassword(b.New); err == nil {
			if err = a.Store.Update(func(m *store.Main) error { m.Settings.PasswordHash, m.Sessions = h, nil; return nil }); err == nil {
				err = a.startSession(w, r)
			}
		}
	case "folders":
		var b struct{ Folders []string }
		if err = readJSON(r, &b); err != nil {
			break
		}
		var clean []string
		if clean, err = cleanFolders(b.Folders); err == nil {
			err = a.set(func(s *store.Settings) error { s.Folders = clean; return nil })
		}
	case "convert":
		b := a.Store.Settings()
		if err = readJSON(r, &b); err != nil {
			break
		}
		err = a.saveConvert(b)
	case "radarr", "sonarr", "sabnzbd":
		var b struct {
			Enabled     bool
			URL, APIKey string
		}
		if err = readJSON(r, &b); err != nil {
			break
		}
		if b.Enabled {
			if _, err = cleanURL(b.URL); err != nil {
				break
			}
		}
		err = a.set(func(s *store.Settings) error {
			x := map[string]*store.Arr{"radarr": &s.Radarr, "sonarr": &s.Sonarr, "sabnzbd": &s.SABnzbd}[part]
			key := store.Secret(strings.TrimSpace(b.APIKey))
			if key == "" {
				if x.URL != "" && !sameHost(x.URL, b.URL) {
					return userErr("Paste the API key again: the address changed.")
				}
				key = x.APIKey
			}
			if b.Enabled && key == "" {
				return userErr("Paste the API key.")
			}
			*x = store.Arr{Enabled: b.Enabled, URL: strings.TrimRight(strings.TrimSpace(b.URL), "/"), APIKey: key}
			return nil
		})
	case "discord":
		var b struct {
			Enabled, Every bool
			Webhook        string
		}
		if err = readJSON(r, &b); err != nil {
			break
		}
		if b.Webhook = strings.TrimSpace(b.Webhook); b.Webhook != "" && !notify.ValidWebhook(b.Webhook) {
			err = userErr("That doesn't look like a Discord webhook address.")
			break
		}
		err = a.set(func(s *store.Settings) error {
			if b.Webhook != "" {
				s.Discord.WebhookURL = store.Secret(b.Webhook)
			}
			s.Discord.Every = b.Every
			if s.Discord.Enabled = b.Enabled; b.Enabled && s.Discord.WebhookURL == "" {
				return userErr("Paste the webhook address.")
			}
			return nil
		})
	default:
		err = userErr("Unknown setting.")
	}
	if err != nil {
		fail(w, err)
		return
	}
	ok(w)
}

func (a *App) saveConvert(b store.Settings) error {
	hour := func(h int) bool { return h >= 0 && h <= 23 }
	switch {
	case !b.Rules.Valid():
		return userErr("One of the advanced numbers is out of range.")
	case b.Method != "auto" && b.Method != media.Intel && b.Method != media.Software:
		return userErr("Unknown method.")
	case !hour(b.From) || !hour(b.To):
		return userErr("Hours go from 0 to 23.")
	case b.PauseFor != "transcode" && b.PauseFor != "any":
		return userErr("Unknown pause setting.")
	case b.SettleDays < 0 || b.SettleDays > 365 || b.HoldDays < 1 || b.HoldDays > 365 || b.HoldCapGB < 50 || b.MinFreeGB < 20:
		return userErr("Keep originals at least 1 day, allow at least 50 GB of them, and leave at least 20 GB free.")
	}
	now := a.Store.Settings()
	if b.Auto && !now.Auto || !b.Review && now.Review {
		if n := a.converted(); n < autoNeeds {
			return userErr("Convert and approve " + itoa(autoNeeds) + " titles yourself first, so you know you like the results. So far: " + itoa(n) + ".")
		}
		if (now.Radarr.Ready() || now.Sonarr.Ready()) && !now.Protect {
			return userErr("Turn on re-download protection first.")
		}
	}
	return a.set(func(s *store.Settings) error {
		s.Rules, s.Method, s.Auto, s.Review, s.From, s.To, s.PauseFor = b.Rules, b.Method, b.Auto, b.Review, b.From, b.To, b.PauseFor
		s.SettleDays, s.HoldDays, s.HoldCapGB, s.MinFreeGB = b.SettleDays, b.HoldDays, b.HoldCapGB, b.MinFreeGB
		s.EnglishOnly, s.DeleteNow, s.FetchSubs, s.FindEnglish, s.ReviewTidy = b.EnglishOnly, b.DeleteNow, b.FetchSubs, b.FindEnglish, b.ReviewTidy
		return nil
	})
}

func cleanURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", userErr("Addresses look like http://localhost:7878")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// sameHost guards saved keys: they're only ever sent back to the address they were saved for.
func sameHost(a, b string) bool {
	x, e1 := url.Parse(strings.TrimSpace(a))
	y, e2 := url.Parse(strings.TrimSpace(b))
	return e1 == nil && e2 == nil && x.Scheme == y.Scheme && strings.EqualFold(x.Host, y.Host)
}

func cleanFolders(in []string) ([]string, error) {
	out := []string{}
	for _, f := range in {
		if f = strings.Trim(strings.TrimSpace(f), `"`); f == "" {
			continue
		}
		f = filepath.Clean(f)
		if st, err := os.Stat(f); err != nil || !st.IsDir() || !filepath.IsAbs(f) {
			return nil, userErr("Can't find the folder " + f + ".")
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) < len(out[j]) })
	keep := []string{}
	for _, f := range out { // a folder inside another would be scanned twice
		in := false
		for _, k := range keep {
			in = in || under(pathKey(f), pathKey(k))
		}
		if !in {
			keep = append(keep, f)
		}
	}
	if len(keep) == 0 {
		return nil, userErr("Choose at least one folder.")
	}
	return keep, nil
}

func (a *App) hTest(w http.ResponseWriter, r *http.Request) {
	var b struct{ URL, APIKey, Webhook string }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	s, app := a.Store.Settings(), r.PathValue("app")
	if app == "discord" {
		hook := strings.TrimSpace(b.Webhook)
		if hook == "" {
			hook = string(s.Discord.WebhookURL)
		}
		if !notify.ValidWebhook(hook) {
			fail(w, userErr("Paste the webhook address first."))
			return
		}
		if err := notify.Discord(r.Context(), hook, "Shrinkarr is connected", "You'll get a message here when something's ready or needs you.", notify.Info); err != nil {
			fail(w, userErr(err.Error()))
			return
		}
		ok(w)
		return
	}
	saved, known := map[string]store.Arr{"radarr": s.Radarr, "sonarr": s.Sonarr, "sabnzbd": s.SABnzbd}[app]
	if !known {
		fail(w, userErr("Unknown app."))
		return
	}
	u, err := cleanURL(b.URL)
	if err != nil {
		fail(w, err)
		return
	}
	key := strings.TrimSpace(b.APIKey)
	if key == "" && sameHost(saved.URL, u) {
		key = string(saved.APIKey)
	}
	if key == "" {
		fail(w, userErr("Paste the API key."))
		return
	}
	v := ""
	if app == "sabnzbd" {
		v, err = (&sab.Client{URL: u, APIKey: key}).Test(r.Context())
	} else {
		var st *arr.SystemStatus
		if st, err = (&arr.Client{Name: map[string]string{"radarr": "Radarr", "sonarr": "Sonarr"}[app], URL: u, APIKey: key}).Status(r.Context()); err == nil {
			v = st.Version
		}
	}
	if err != nil {
		fail(w, userErr(sentence(err.Error())))
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "version": v})
}

func (a *App) hDetect(w http.ResponseWriter, r *http.Request) {
	switch r.PathValue("app") {
	case "radarr":
		writeJSON(w, 200, arr.Detect("Radarr"))
	case "sonarr":
		writeJSON(w, 200, arr.Detect("Sonarr"))
	case "sabnzbd":
		writeJSON(w, 200, sab.Detect())
	default:
		fail(w, userErr("Unknown app."))
	}
}

// hSuggest offers the folders Radarr, Sonarr and Plex already use.
func (a *App) hSuggest(w http.ResponseWriter, r *http.Request) {
	seen, out := map[string]bool{}, []string{}
	add := func(p string) {
		if st, err := os.Stat(p); err == nil && st.IsDir() && !seen[pathKey(p)] {
			seen[pathKey(p)] = true
			out = append(out, filepath.Clean(p))
		}
	}
	for _, c := range []*arr.Client{a.Radarr(), a.Sonarr()} {
		if c != nil {
			if fs, err := c.RootFolders(r.Context()); err == nil {
				for _, f := range fs {
					add(f.Path)
				}
			}
		}
	}
	if p := a.Plex(); p != nil {
		if ls, err := p.Libraries(r.Context()); err == nil {
			for _, l := range ls {
				for _, x := range l.Location {
					add(x.Path)
				}
			}
		}
	}
	writeJSON(w, 200, out)
}

func (a *App) hBrowse(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	type item struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	dirs := []item{}
	if p == "" && runtime.GOOS == "windows" {
		for c := 'A'; c <= 'Z'; c++ {
			d := string(c) + `:\`
			if _, err := os.Stat(d); err == nil {
				dirs = append(dirs, item{d, d})
			}
		}
		writeJSON(w, 200, map[string]any{"path": "", "parent": "", "dirs": dirs})
		return
	}
	if p == "" {
		p = "/"
	}
	p = filepath.Clean(p)
	es, err := os.ReadDir(p)
	if err != nil {
		fail(w, userErr("Can't open that folder."))
		return
	}
	for _, e := range es {
		full := filepath.Join(p, e.Name())
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !skipDir(full, e.Name()) {
			dirs = append(dirs, item{e.Name(), full})
		}
	}
	parent := filepath.Dir(p)
	if parent == p {
		parent = ""
	}
	writeJSON(w, 200, map[string]any{"path": p, "parent": parent, "dirs": dirs})
}

func (a *App) hProtection(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, c := range []*arr.Client{a.Radarr(), a.Sonarr()} {
		if c != nil {
			on, err := c.Protected(r.Context())
			x := map[string]any{"app": c.Name, "on": on}
			if err != nil {
				x["error"] = sentence(err.Error())
			}
			out = append(out, x)
		}
	}
	writeJSON(w, 200, map[string]any{"on": a.Store.Settings().Protect, "apps": out, "format": arr.FormatName, "score": arr.FormatScore})
}

// hRun starts automatic work now, whatever its hours say, or goes back to them.
func (a *App) hRun(w http.ResponseWriter, r *http.Request) {
	var b struct{ On bool }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	if err := a.set(func(s *store.Settings) error {
		if b.On && !s.Auto {
			return userErr("Turn on Convert automatically in Settings first.")
		}
		s.RunUntil = time.Time{}
		if b.On {
			s.RunUntil, s.Paused = nextStart(time.Now(), s.From), false
		}
		return nil
	}); err != nil {
		fail(w, err)
		return
	}
	a.poke()
	ok(w)
}

func (a *App) hProtect(w http.ResponseWriter, r *http.Request) {
	var b struct{ On bool }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	if !b.On && a.Store.Settings().Auto {
		fail(w, userErr("Turn off automatic conversions first."))
		return
	}
	for _, c := range []*arr.Client{a.Radarr(), a.Sonarr()} {
		if c == nil {
			continue
		}
		var err error
		if b.On {
			_, err = c.Protect(ctx)
		} else {
			err = c.Unprotect(ctx)
		}
		if err != nil {
			fail(w, err)
			return
		}
	}
	if err := a.set(func(s *store.Settings) error { s.Protect = b.On; return nil }); err != nil {
		fail(w, err)
		return
	}
	ok(w)
}

func (a *App) hComplete(w http.ResponseWriter, r *http.Request) {
	if err := a.set(func(s *store.Settings) error {
		if len(s.Folders) == 0 {
			return userErr("Choose your folders first.")
		}
		s.SetupComplete = true
		return nil
	}); err != nil {
		fail(w, err)
		return
	}
	_ = a.StartScan()
	ok(w)
}

func (a *App) hHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.Health(r.Context()))
}
func (a *App) hEvents(w http.ResponseWriter, r *http.Request) {
	out := []store.Event{}
	a.Store.Read(func(m *store.Main) {
		for i := len(m.Events) - 1; i >= 0; i-- {
			out = append(out, m.Events[i])
		}
	})
	writeJSON(w, 200, out)
}
