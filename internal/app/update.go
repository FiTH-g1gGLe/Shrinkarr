package app

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// UpdateAPIURL is where Shrinkarr asks GitHub for the newest release.
var UpdateAPIURL = "https://api.github.com/repos/FiTH-g1gGLe/Shrinkarr/releases/latest"

// releaseHosts are the only places update files are downloaded from.
var releaseHosts = map[string]bool{"github.com": true, "objects.githubusercontent.com": true, "release-assets.githubusercontent.com": true}

// exePath finds the running program (a variable so tests can point it at a
// scratch file).
var exePath = os.Executable

const dumbVersion = "0.0.0" // a build from source without a version: never updates

// UpdateInfo is what the Settings page shows.
type UpdateInfo struct {
	Current   string    `json:"current"`
	Latest    string    `json:"latest,omitempty"`
	Available bool      `json:"available"`
	Notes     string    `json:"notes,omitempty"`
	URL       string    `json:"url,omitempty"` // release page
	Published time.Time `json:"published,omitempty"`
	Checked   time.Time `json:"checked,omitempty"`
	// How: "button" (Shrinkarr can update itself), "docker" (pull the new
	// image), or "manual" (download it yourself).
	How      string `json:"how"`
	Error    string `json:"error,omitempty"`
	Updating bool   `json:"updating,omitempty"`
	Busy     bool   `json:"busy,omitempty"` // a file is being worked on
	Soon     bool   `json:"soon,omitempty"` // updates when that's done
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	HTMLURL     string    `json:"html_url"`
	Body        string    `json:"body"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

type updater struct {
	mu       sync.Mutex
	rel      *ghRelease
	checked  time.Time
	err      string
	updating bool
}

// assetName is the download for this computer.
func assetName() string {
	if runtime.GOOS == "windows" {
		return "Shrinkarr-Windows.zip"
	}
	return "Shrinkarr-Linux-" + runtime.GOARCH + ".tar.gz"
}

func updateHow() string {
	switch {
	case runtime.GOOS == "windows" || runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64"):
		return "button"
	}
	return "manual"
}

// newerVersion reports whether version a is newer than b ("0.1.54" > "0.1.53").
func newerVersion(a, b string) bool {
	pa, pb := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// checkUpdate asks GitHub for the newest release.
func (a *App) checkUpdate(ctx context.Context) error {
	if Version == dumbVersion {
		return nil
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, UpdateAPIURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Shrinkarr/"+Version)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	var rel ghRelease
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			err = fmt.Errorf("GitHub answered %d", resp.StatusCode)
			if resp.StatusCode == 404 {
				err = errors.New("the GitHub project is private, so new versions have to be downloaded from GitHub by hand")
			}
		} else {
			err = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rel)
		}
	}
	a.upd.mu.Lock()
	defer a.upd.mu.Unlock()
	a.upd.checked = time.Now()
	if err != nil {
		a.upd.err = "Couldn't check for updates: " + err.Error()
		return err
	}
	a.upd.rel, a.upd.err = &rel, ""
	return nil
}

func (a *App) jobUpdateCheck(ctx context.Context) (string, error) {
	if Version == dumbVersion {
		return "Development build: no update checks", nil
	}
	if err := a.checkUpdate(ctx); err != nil {
		return "", err
	}
	info := a.updateInfo()
	if info.Available {
		return "Version " + info.Latest + " is available", nil
	}
	return "Up to date", nil
}

func (a *App) updateInfo() UpdateInfo {
	a.mu.Lock()
	soon := a.updSoon
	a.mu.Unlock()
	busy := a.working()
	a.upd.mu.Lock()
	defer a.upd.mu.Unlock()
	out := UpdateInfo{Current: Version, How: updateHow(), Checked: a.upd.checked, Error: a.upd.err, Updating: a.upd.updating, Busy: busy, Soon: soon}
	if r := a.upd.rel; r != nil {
		out.Latest, out.URL, out.Published = strings.TrimPrefix(r.TagName, "v"), r.HTMLURL, r.PublishedAt
		out.Notes = r.Body
		if len(out.Notes) > 1500 {
			out.Notes = out.Notes[:1500]
		}
		out.Available = Version != dumbVersion && newerVersion(out.Latest, Version)
	}
	return out
}

func (a *App) hUpdate(w http.ResponseWriter, r *http.Request) {
	a.upd.mu.Lock()
	stale := time.Since(a.upd.checked) > 30*time.Minute
	a.upd.mu.Unlock()
	if r.URL.Query().Get("check") == "1" || stale && Version != dumbVersion {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		_ = a.checkUpdate(ctx)
		cancel()
	}
	writeJSON(w, 200, a.updateInfo())
}

// hInstallUpdate updates now or, in the middle of a file, as soon as it's done.
func (a *App) hInstallUpdate(w http.ResponseWriter, r *http.Request) {
	var b struct{ Cancel bool }
	if err := readJSON(r, &b); err != nil {
		fail(w, err)
		return
	}
	if b.Cancel || a.working() {
		a.mu.Lock()
		a.updSoon = !b.Cancel
		a.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "soon": !b.Cancel})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	latest, err := a.install(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "version": latest})
}

// updateNow runs the update that was waiting for a quiet moment.
func (a *App) updateNow() {
	a.mu.Lock()
	a.updSoon = false
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Minute)
	defer cancel()
	if _, err := a.install(ctx); err != nil {
		a.warn("The update didn't work", err.Error())
		return
	}
	select { // nothing new starts before the restart
	case <-a.ctx.Done():
	case <-time.After(20 * time.Second):
	}
}

// install downloads the new version, checks it against GitHub's published
// checksum, swaps it in and restarts Shrinkarr.
func (a *App) install(ctx context.Context) (string, error) {
	if updateHow() != "button" {
		return "", userErr("Shrinkarr can't update itself here. In Docker, pull the new image (see the guide).")
	}
	if a.Restart == nil {
		return "", userErr("This copy of Shrinkarr can't restart itself. Download the new version from GitHub instead.")
	}
	a.upd.mu.Lock()
	if a.upd.updating {
		a.upd.mu.Unlock()
		return "", userErr("An update is already under way.")
	}
	rel := a.upd.rel
	if rel == nil || !newerVersion(rel.TagName, Version) {
		a.upd.mu.Unlock()
		return "", userErr("You're already on the newest version.")
	}
	a.upd.updating = true
	a.upd.mu.Unlock()
	failed := func(err error) (string, error) {
		a.upd.mu.Lock()
		a.upd.updating = false
		a.upd.mu.Unlock()
		a.logf("update to %s failed: %v", rel.TagName, err)
		return "", err
	}
	newExe, err := a.downloadUpdate(ctx, rel)
	if err != nil {
		return failed(err)
	}
	if err := swapExe(newExe); err != nil {
		_ = os.Remove(newExe)
		return failed(userErr("Downloaded the update but couldn't put it in place: " + err.Error()))
	}
	latest := strings.TrimPrefix(rel.TagName, "v")
	a.logf("updated from %s to %s ; restarting", Version, latest)
	a.Store.Event("action", "Updating Shrinkarr", fmt.Sprintf("%s → %s", Version, latest))
	go func() {
		time.Sleep(1500 * time.Millisecond) // let the answer reach the browser
		a.swapMu.Lock()                     // and never cut a swap short
		a.Restart()
		a.swapMu.Unlock()
	}()
	return latest, nil
}

// downloadUpdate fetches this computer's file from the release, checks its
// SHA-256 against the release's SHA256SUMS.txt and unpacks the program next
// to the running one. It returns the new program's path.
func (a *App) downloadUpdate(ctx context.Context, rel *ghRelease) (string, error) {
	var fileURL, sumsURL string
	want := assetName()
	for _, as := range rel.Assets {
		switch as.Name {
		case want:
			fileURL = as.URL
		case "SHA256SUMS.txt":
			sumsURL = as.URL
		}
	}
	if fileURL == "" {
		return "", userErr("The new release has no " + want + " yet. Try again in a few minutes.")
	}
	if sumsURL == "" {
		return "", userErr("The new release has no checksum file, so Shrinkarr won't install it automatically. Download it from GitHub instead.")
	}
	sums, err := fetchRelease(ctx, sumsURL, 1<<20)
	if err != nil {
		return "", err
	}
	wantSum := ""
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == want {
			wantSum = strings.ToLower(f[0])
		}
	}
	if wantSum == "" {
		return "", userErr("The checksum file doesn't list " + want + ".")
	}
	archive, err := fetchRelease(ctx, fileURL, 700<<20)
	if err != nil {
		return "", err
	}
	got := sha256.Sum256(archive)
	if hex.EncodeToString(got[:]) != wantSum {
		return "", userErr("The download didn't match GitHub's checksum, so it wasn't installed. Try again later.")
	}
	bin, err := extractProgram(archive, want)
	if err != nil {
		return "", err
	}
	exe, err := exePath()
	if err != nil {
		return "", err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	tmp := exe + ".update"
	if err := os.WriteFile(tmp, bin, 0o755); err != nil {
		return "", userErr("Couldn't save the update next to Shrinkarr: " + err.Error())
	}
	return tmp, nil
}

func fetchRelease(ctx context.Context, raw string, max int64) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !releaseHosts[u.Hostname()] {
		return nil, userErr("Refusing to download an update from " + raw)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	req.Header.Set("User-Agent", "Shrinkarr/"+Version)
	c := &http.Client{Timeout: 15 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 || r.URL.Scheme != "https" || !releaseHosts[r.URL.Hostname()] {
			return errors.New("unexpected redirect to " + r.URL.Host)
		}
		return nil
	}}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("couldn't download the update: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("couldn't download the update: GitHub answered %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("couldn't download the update: %w", err)
	}
	if int64(len(b)) > max {
		return nil, errors.New("the update is bigger than expected")
	}
	return b, nil
}

// extractProgram pulls shrinkarr.exe (Windows zip) or shrinkarr (Linux tarball)
// out of a release download.
func extractProgram(archive []byte, name string) ([]byte, error) {
	if strings.HasSuffix(name, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if strings.EqualFold(path.Base(f.Name), "shrinkarr.exe") {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, 300<<20))
			}
		}
		return nil, errors.New("shrinkarr.exe isn't in the download")
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, errors.New("shrinkarr isn't in the download")
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == "shrinkarr" {
			return io.ReadAll(io.LimitReader(tr, 300<<20))
		}
	}
}

// swapExe puts the new program in place of the running one. A running
// program can be renamed (even on Windows) but not overwritten, so the old
// one becomes shrinkarr.exe.old and is tidied up on the next update.
func swapExe(newPath string) error {
	exe, err := exePath()
	if err != nil {
		return err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(newPath, exe); err != nil {
		_ = os.Rename(old, exe) // put it back
		return err
	}
	return nil
}

// SetExePath tells Shrinkarr where its program file is, found at start-up
// (after an update the running file has been renamed).
func SetExePath(p string) {
	if p != "" {
		exePath = func() (string, error) { return p, nil }
	}
}
