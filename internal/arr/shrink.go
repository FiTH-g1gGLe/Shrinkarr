package arr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Group is the release group given to every file Shrinkarr makes. No download
// has it, so Radarr and Sonarr can tell ours apart.
const Group = "Shrinkarr"

// FormatName is the custom format that recognises our files, and FormatScore
// is enough to outweigh TRaSH's -10000 for 1080p x265 and stop upgrades.
const (
	FormatName  = "Shrinkarr (converted)"
	FormatScore = 30000
)

// Title is a film or show, enough to label files and find their folder.
type Title struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Year  int    `json:"year"`
	Path  string `json:"path"`
	Lang  struct {
		Name string `json:"name"`
	} `json:"originalLanguage"`
	Images []struct {
		Type string `json:"coverType"`
		URL  string `json:"remoteUrl"`
	} `json:"images"`
}

func (t Title) Poster() string {
	for _, i := range t.Images {
		if i.Type == "poster" && strings.HasPrefix(i.URL, "https://") {
			return strings.Replace(i.URL, "/original/", "/w342/", 1)
		}
	}
	return ""
}

func (c *Client) kind() string {
	if c.Name == "Sonarr" {
		return "series"
	}
	return "movie"
}
func (c *Client) fileKind() string {
	if c.Name == "Sonarr" {
		return "episodefile"
	}
	return "moviefile"
}

var slowClient = &http.Client{Timeout: 3 * time.Minute}

func (c *Client) Titles(ctx context.Context) ([]Title, error) {
	var t []Title
	err := c.doWith(ctx, slowClient, http.MethodGet, "/"+c.kind(), nil, nil, &t)
	return t, err
}

// MediaFile is a file as Radarr/Sonarr knows it.
type MediaFile struct {
	ID    int    `json:"id"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Group string `json:"releaseGroup"`
}

func (c *Client) Files(ctx context.Context, id int) ([]MediaFile, error) {
	var f []MediaFile
	err := c.GetJSON(ctx, fmt.Sprintf("/%s?%sId=%d", c.fileKind(), c.kind(), id), &f)
	return f, err
}

func SamePath(a, b string) bool {
	return strings.EqualFold(filepath.ToSlash(filepath.Clean(a)), filepath.ToSlash(filepath.Clean(b)))
}

func (c *Client) FileAt(ctx context.Context, id int, path string) (*MediaFile, error) {
	fs, err := c.Files(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		if SamePath(f.Path, path) {
			return &f, nil
		}
	}
	return nil, nil
}

// WhyNot asks why a file on disk isn't in the library: "" when it won't say.
func (c *Client) WhyNot(ctx context.Context, id int, path string) string {
	key := "movieId"
	if c.Name == "Sonarr" {
		key = "seriesId"
	}
	var l []struct {
		Path       string `json:"path"`
		Rejections []struct {
			Reason string `json:"reason"`
		} `json:"rejections"`
	}
	q := url.Values{"folder": {folderOf(path)}, key: {strconv.Itoa(id)}, "filterExistingFiles": {"false"}}
	if c.GetJSON(ctx, "/manualimport?"+q.Encode(), &l) != nil {
		return ""
	}
	for _, f := range l {
		if SamePath(f.Path, path) && len(f.Rejections) > 0 {
			return f.Rejections[0].Reason
		}
	}
	return ""
}

// folderOf keeps Windows paths intact wherever this runs.
func folderOf(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i > 0 {
		return p[:i]
	}
	return p
}

// SetGroup labels one file with a release group.
func (c *Client) SetGroup(ctx context.Context, fileID int, group string) error {
	key := "movieFileIds"
	if c.Name == "Sonarr" {
		key = "episodeFileIds"
	}
	one := fmt.Sprintf("/%s/%d", c.fileKind(), fileID)
	err := c.PutJSON(ctx, "/"+c.fileKind()+"/editor", map[string]any{key: []int{fileID}, "releaseGroup": group})
	var now obj
	if gerr := c.GetJSON(ctx, one, &now); gerr != nil {
		return gerr
	}
	if g, _ := now["releaseGroup"].(string); g == group {
		return nil
	}
	// Versions without the bulk editor: change the single file instead.
	now["releaseGroup"] = group
	if perr := c.PutJSON(ctx, one, now); perr != nil {
		return errors.Join(err, perr)
	}
	now = nil
	if gerr := c.GetJSON(ctx, one, &now); gerr != nil {
		return gerr
	}
	if g, _ := now["releaseGroup"].(string); g != group {
		return errors.New(c.Name + " didn't keep the marker on the file")
	}
	return nil
}

// Rescan makes Radarr/Sonarr look at a title's folder now, and waits.
func (c *Client) Rescan(ctx context.Context, id int) error {
	body := map[string]any{"name": "RescanMovie", "movieId": id}
	if c.Name == "Sonarr" {
		body = map[string]any{"name": "RescanSeries", "seriesId": id}
	}
	var cmd struct {
		ID     int    `json:"id"`
		Status string `json:"status"`
	}
	if err := c.PostJSON(ctx, "/command", body, &cmd); err != nil {
		return err
	}
	for range 60 {
		if cmd.Status == "completed" {
			return nil
		}
		if cmd.Status == "failed" || cmd.Status == "aborted" {
			return errors.New(c.Name + " couldn't rescan the folder")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rescanWait):
		}
		if err := c.GetJSON(ctx, fmt.Sprintf("/command/%d", cmd.ID), &cmd); err != nil {
			return err
		}
	}
	return errors.New(c.Name + " took too long to rescan the folder")
}

var rescanWait = 2 * time.Second

// Busy reports whether a title is being downloaded or imported.
func (c *Client) Busy(ctx context.Context, id int) (bool, error) {
	q, err := c.Queue(ctx)
	if err != nil {
		return false, err
	}
	for _, x := range q {
		if c.Name == "Sonarr" && x.SeriesID == id || c.Name != "Sonarr" && x.MovieID == id {
			return true, nil
		}
	}
	return false, nil
}

// Search asks for another copy of a film or episode. Radarr and Sonarr decide
// what to fetch, by their own rules. Nothing here touches the copy you have.
func (c *Client) Search(ctx context.Context, id, season, episode int) error {
	if c.Name != "Sonarr" {
		return c.Command(ctx, obj{"name": "MoviesSearch", "movieIds": []int{id}})
	}
	var eps []struct {
		ID      int `json:"id"`
		Season  int `json:"seasonNumber"`
		Episode int `json:"episodeNumber"`
	}
	if err := c.GetJSON(ctx, fmt.Sprintf("/episode?seriesId=%d", id), &eps); err != nil {
		return err
	}
	for _, e := range eps {
		if e.Season == season && e.Episode == episode {
			return c.Command(ctx, obj{"name": "EpisodeSearch", "episodeIds": []int{e.ID}})
		}
	}
	return errors.New("Sonarr doesn't know that episode")
}

// ---------- re-download protection ----------

func numOf(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

type obj = map[string]any

func (c *Client) format(ctx context.Context) (id float64, err error) {
	var cfs []obj
	if err := c.GetJSON(ctx, "/customformat", &cfs); err != nil {
		return 0, err
	}
	for _, f := range cfs {
		if f["name"] == FormatName {
			return numOf(f["id"]), nil
		}
	}
	return 0, nil
}

// Protected checks our rule is there with its score in every quality profile.
func (c *Client) Protected(ctx context.Context) (bool, error) {
	id, err := c.format(ctx)
	if err != nil || id == 0 {
		return false, err
	}
	var ps []obj
	if err := c.GetJSON(ctx, "/qualityprofile", &ps); err != nil {
		return false, err
	}
	for _, p := range ps {
		if score(p, id) != FormatScore {
			return false, nil
		}
	}
	return len(ps) > 0, nil
}

func score(p obj, id float64) float64 {
	items, _ := p["formatItems"].([]any)
	for _, it := range items {
		if m, _ := it.(obj); numOf(m["format"]) == id {
			return numOf(m["score"])
		}
	}
	return 0
}

// Protect adds the rule, or puts its score back if something (such as a
// Recyclarr sync) reset it. It returns how many profiles it changed.
func (c *Client) Protect(ctx context.Context) (int, error) {
	id, err := c.format(ctx)
	if err != nil {
		return 0, err
	}
	if id == 0 {
		var made obj
		if err := c.PostJSON(ctx, "/customformat", obj{"name": FormatName, "includeCustomFormatWhenRenaming": false, "specifications": []any{obj{
			"name": "Made by Shrinkarr", "implementation": "ReleaseGroupSpecification", "negate": false, "required": true,
			"fields": []any{obj{"name": "value", "value": "^" + Group + "$"}}}}}, &made); err != nil {
			return 0, err
		}
		if id = numOf(made["id"]); id == 0 {
			return 0, errors.New(c.Name + " didn't keep the new rule")
		}
	}
	var ps []obj
	if err := c.GetJSON(ctx, "/qualityprofile", &ps); err != nil {
		return 0, err
	}
	n := 0
	for _, p := range ps {
		if score(p, id) == FormatScore {
			continue
		}
		items, _ := p["formatItems"].([]any)
		found := false
		for _, it := range items {
			if m, _ := it.(obj); numOf(m["format"]) == id {
				m["score"], found = FormatScore, true
			}
		}
		if !found {
			p["formatItems"] = append(items, obj{"format": id, "name": FormatName, "score": FormatScore})
		}
		if err := c.PutJSON(ctx, fmt.Sprintf("/qualityprofile/%d", int(numOf(p["id"]))), p); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Unprotect removes the rule again.
func (c *Client) Unprotect(ctx context.Context) error {
	id, err := c.format(ctx)
	if err != nil || id == 0 {
		return err
	}
	return c.DeleteJSON(ctx, fmt.Sprintf("/customformat/%d", int(id)))
}
