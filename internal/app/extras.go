package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/FiTH-g1gGLe/shrinkarr/internal/arr"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/media"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/plex"
	"github.com/FiTH-g1gGLe/shrinkarr/internal/store"
)

// ---------- finding a file in Plex ----------

// plexIndex remembers which Plex item each file belongs to.
type plexIndex struct {
	keys  map[string]string
	built time.Time
}

var indexGap = 10 * time.Minute

// plexKey is the Plex item for a file, or "" when Plex doesn't have it.
func (a *App) plexKey(ctx context.Context, p *plex.Server, path string) (string, error) {
	a.plexMu.Lock()
	defer a.plexMu.Unlock()
	if k := a.index.keys[pathKey(path)]; k != "" || time.Since(a.index.built) < indexGap {
		return k, nil
	}
	libs, err := p.Libraries(ctx)
	if err != nil {
		return "", err
	}
	keys := map[string]string{}
	for _, l := range libs {
		kind := 1
		if l.Type == "show" {
			kind = 4
		}
		items, err := p.AllItems(ctx, l.Key, kind)
		if err != nil {
			return "", err
		}
		for _, it := range items {
			for _, m := range it.Media {
				for _, x := range m.Part {
					keys[pathKey(x.File)] = it.RatingKey
				}
			}
		}
	}
	a.index = plexIndex{keys, time.Now()}
	return keys[pathKey(path)], nil
}

// plexSees reports whether Plex has noticed the file as it is now.
func (a *App) plexSees(ctx context.Context, path string, size int64) (bool, error) {
	p := a.Plex()
	k, err := a.plexKey(ctx, p, path)
	if err != nil || k == "" {
		return false, err
	}
	it, err := p.Metadata(ctx, k)
	if err != nil {
		a.plexMu.Lock()
		delete(a.index.keys, pathKey(path)) // Plex may have made a new item for it
		a.plexMu.Unlock()
		return false, err
	}
	for _, m := range it.Media {
		for _, x := range m.Part {
			if arr.SamePath(x.File, path) && x.Size == size {
				return true, nil
			}
		}
	}
	return false, nil
}

// ---------- missing English subtitles ----------

const (
	askAgain    = 30 * 24 * time.Hour
	subsPerDay  = 20
	copyPerDay  = 5
	subsPerTurn = 3
)

func (a *App) asks(copies bool) map[string]store.Ask {
	out := map[string]store.Ask{}
	a.Store.Read(func(m *store.Main) {
		src := m.SubAsks
		if copies {
			src = m.CopyAsks
		}
		for k, v := range src {
			out[k] = v
		}
	})
	return out
}

func (a *App) noteAsk(copies bool, path, note string, got bool) {
	_ = a.Store.Update(func(m *store.Main) error {
		dst := m.SubAsks
		if copies {
			dst = m.CopyAsks
		}
		dst[path] = store.Ask{At: time.Now(), Note: note, Got: got}
		return nil
	})
}

func today(m map[string]store.Ask) (n int) {
	for _, x := range m {
		if time.Since(x.At) < 24*time.Hour {
			n++
		}
	}
	return
}

// fetchSubs asks Plex for the subtitles a few files are missing. It leaves
// files alone that are about to change, so it's only done once.
func (a *App) fetchSubs() {
	s := a.Store.Settings()
	if !s.SetupComplete || !s.FetchSubs || s.Paused || a.Plex() == nil {
		return
	}
	asked := a.asks(false)
	left := min(subsPerDay-today(asked), subsPerTurn)
	if left <= 0 {
		return
	}
	var l []Row
	for _, r := range a.rows() {
		if x, ok := asked[r.Path]; r.NoSubs && !r.Never && r.JobID == 0 && r.Settled && r.Action == media.Leave && (!ok || time.Since(x.At) > askAgain) {
			l = append(l, r)
		}
	}
	// Foreign films need them most.
	sort.Slice(l, func(i, j int) bool {
		if l[i].NoEnglish != l[j].NoEnglish {
			return l[i].NoEnglish
		}
		return l[i].Path < l[j].Path
	})
	bad := 0
	for _, r := range l {
		if left <= 0 {
			return
		}
		if _, err := a.getSubs(a.ctx, r); err != nil {
			a.logf("subtitles for %s: %v", r.Path, err)
			if bad++; bad == 3 {
				return // Plex is having a moment: try again next time
			}
			continue // one awkward file mustn't hold up the rest
		}
		left--
	}
}

// getSubs asks for one file's subtitles and says what happened.
func (a *App) getSubs(ctx context.Context, r Row) (string, error) {
	p := a.Plex()
	if p == nil {
		return "", userErr("Connect Plex first.")
	}
	done := func(note string, got bool) (string, error) {
		a.noteAsk(false, r.Path, note, got)
		return note, nil
	}
	k, err := a.plexKey(ctx, p, r.Path)
	if err != nil {
		return "", err
	}
	if k == "" {
		return done("Plex doesn't have this file", false)
	}
	it, err := p.Metadata(ctx, k)
	if err != nil {
		return "", err
	}
	if it.EnglishSubs() {
		return done("Plex already has English subtitles for it", true)
	}
	found, err := p.FindSubs(ctx, k)
	if err != nil {
		return "", err
	}
	if len(found) == 0 {
		return done("Plex couldn't find any English subtitles", false)
	}
	if err := p.GetSubs(ctx, k, found[0]); err != nil {
		return "", err
	}
	note := "Plex is downloading English subtitles"
	if !found[0].Perfect {
		note += ". They weren't made for this exact copy, so the timing may be off"
	}
	a.Store.Event("fix", "English subtitles for "+strings.TrimSpace(r.Name+" "+r.Label), note)
	return done(note, true)
}

// ---------- files with no English sound ----------

// findEnglish asks Radarr or Sonarr for another copy of English titles that
// somehow came without English sound. Foreign films are left to the owner:
// many of them were never dubbed.
func (a *App) findEnglish() {
	s := a.Store.Settings()
	if !s.SetupComplete || !s.FindEnglish || s.Paused {
		return
	}
	asked := a.asks(true)
	left := copyPerDay - today(asked)
	for _, r := range a.rows() {
		if left <= 0 {
			return
		}
		if x, ok := asked[r.Path]; !r.NoEnglish || r.Never || r.JobID != 0 || !strings.EqualFold(r.Lang, "english") || ok && time.Since(x.At) < askAgain {
			continue
		}
		if _, err := a.askCopy(a.ctx, r); err != nil {
			a.logf("asking for an English copy of %s: %v", r.Path, err)
			continue
		}
		left--
	}
}

func (a *App) askCopy(ctx context.Context, r Row) (string, error) {
	c := a.arrFor(r.App)
	if c == nil || r.ArrID == 0 {
		return "", userErr("Radarr and Sonarr don't know this file, so there's nobody to ask.")
	}
	if busy, err := c.Busy(ctx, r.ArrID); err != nil {
		return "", err
	} else if busy {
		return "", userErr(c.Name + " is already downloading something for this title.")
	}
	season, ep := 0, 0
	if r.App == "sonarr" {
		if n, _ := fmt.Sscanf(r.Label, "S%dE%d", &season, &ep); n != 2 {
			return "", userErr("Can't tell which episode this is.")
		}
	}
	if err := c.Search(ctx, r.ArrID, season, ep); err != nil {
		return "", err
	}
	note := "Asked " + c.Name + " to look for a copy with English sound"
	a.noteAsk(true, r.Path, note, false)
	a.Store.Event("action", note, strings.TrimSpace(r.Name+" "+r.Label)+". The copy you have stays until a better one arrives")
	return note, nil
}

// ---------- subtitle files next to a film ----------

var subExt = map[string]bool{".srt": true, ".ass": true, ".ssa": true, ".vtt": true, ".sub": true}

// sideSubs reports whether a film has full English (or unlabelled) subtitles
// in a file beside it, such as Film.srt or Film.en.srt.
func sideSubs(film string, names []string) bool {
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(film), filepath.Ext(film)))
	for _, n := range names {
		n = strings.ToLower(n)
		rest, ok := strings.CutPrefix(strings.TrimSuffix(n, filepath.Ext(n)), stem)
		if !ok || rest != "" && rest[0] != '.' {
			continue
		}
		eng, forced, other := false, false, false
		for _, w := range strings.Split(rest, ".") {
			switch w {
			case "":
			case "en", "eng", "english", "en-gb", "en-us":
				eng = true
			case "forced", "foreign":
				forced = true
			case "sdh", "cc", "hi", "default":
			default:
				other = true
			}
		}
		if !forced && (eng || !other) {
			return true
		}
	}
	return false
}

// findRow looks one file up.
func (a *App) findRow(path string) (Row, error) {
	for _, r := range a.rows() {
		if r.Path == path {
			return r, nil
		}
	}
	return Row{}, userErr("That file isn't in the library any more.")
}

var errPlexLate = errors.New("Plex hasn't picked up the new file yet")
