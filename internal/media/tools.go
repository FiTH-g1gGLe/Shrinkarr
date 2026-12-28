package media

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Tools is where FFmpeg lives.
type Tools struct{ FFmpeg, FFprobe string }

// FindTools looks in each folder (and its "ffmpeg" subfolder), then the PATH.
func FindTools(dirs ...string) (*Tools, error) {
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	for _, d := range dirs {
		for _, dd := range []string{d, filepath.Join(d, "ffmpeg")} {
			t := &Tools{FFmpeg: filepath.Join(dd, "ffmpeg"+ext), FFprobe: filepath.Join(dd, "ffprobe"+ext)}
			if isFile(t.FFmpeg) && isFile(t.FFprobe) {
				return t, nil
			}
		}
	}
	a, err1 := exec.LookPath("ffmpeg")
	b, err2 := exec.LookPath("ffprobe")
	if err1 != nil || err2 != nil {
		return nil, errors.New("FFmpeg is missing. Unzip the whole Shrinkarr download, keeping the ffmpeg folder next to shrinkarr.exe")
	}
	return &Tools{FFmpeg: a, FFprobe: b}, nil
}

func isFile(p string) bool { st, err := os.Stat(p); return err == nil && st.Mode().IsRegular() }

func (t *Tools) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...)
	quiet(c)
	c.WaitDelay = 10 * time.Second
	return c
}

// Holder pauses and resumes whatever FFmpeg is doing right now.
type Holder struct {
	mu     sync.Mutex
	proc   *os.Process
	paused bool
}

func (h *Holder) set(p *os.Process) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.proc = p
	if p != nil && h.paused {
		_ = suspend(p)
	}
}

// Pause freezes (or lets go of) the running FFmpeg; it carries on from the same spot.
func (h *Holder) Pause(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.paused == on {
		return
	}
	h.paused = on
	if h.proc != nil {
		if on {
			_ = suspend(h.proc)
		} else {
			_ = resume(h.proc)
		}
	}
}

func (h *Holder) Paused() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.paused }

// run runs FFmpeg, reporting how many seconds of video and frames are done.
func (t *Tools) run(ctx context.Context, h *Holder, progress func(sec float64, frames int64), args ...string) error {
	full := append([]string{"-hide_banner", "-nostdin", "-y", "-v", "error", "-progress", "pipe:1", "-stats_period", "1"}, args...)
	c := t.command(ctx, t.FFmpeg, full...)
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	var errOut tail
	c.Stderr = &errOut
	if err := c.Start(); err != nil {
		return err
	}
	if h != nil {
		h.set(c.Process)
		defer h.set(nil)
	}
	sc := bufio.NewScanner(out)
	var frames int64
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "frame":
			frames, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		case "out_time_us":
			us, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if progress != nil {
				progress(float64(max(us, 0))/1e6, frames)
			}
		}
	}
	_, _ = io.Copy(io.Discard, out)
	if err := c.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := lastLines(errOut.String(), 3)
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("FFmpeg: %s", msg)
	}
	if s := strings.TrimSpace(errOut.String()); s != "" {
		return &Warnings{lastLines(s, 3)}
	}
	return nil
}

// Warnings means FFmpeg finished but complained along the way.
type Warnings struct{ Msg string }

func (w *Warnings) Error() string { return "FFmpeg finished with warnings: " + w.Msg }

func ignoreWarnings(err error) error {
	var w *Warnings
	if errors.As(err, &w) {
		return nil
	}
	return err
}

type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 16384 {
		t.b = t.b[len(t.b)-8192:]
	}
	return len(p), nil
}
func (t *tail) String() string { return string(t.b) }

func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r", "\n")), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	out := strings.Join(l, " / ")
	if len(out) > 500 {
		out = out[:500]
	}
	return out
}

// Encoders.
const (
	Intel    = "intel"
	Software = "software"
)

type Encoder struct {
	Kind string
	Q    int
}

// Range is the quality numbers to search: low = better picture, high = smaller file.
func Range(kind string) (lo, hi int) {
	if kind == Intel {
		return 16, 32
	}
	return 14, 30
}

func (e Encoder) args() []string {
	if e.Kind == Intel {
		return []string{"-c:v", "hevc_qsv", "-preset", "slower", "-profile:v", "main10", "-global_quality", strconv.Itoa(e.Q), "-g", "240", "-pix_fmt", "p010le"}
	}
	return []string{"-c:v", "libx265", "-preset", "medium", "-profile:v", "main10", "-crf", strconv.Itoa(e.Q), "-pix_fmt", "yuv420p10le",
		"-x265-params", "log-level=error:aq-mode=3:keyint=240"}
}

// TryIntel checks that Intel's video chip really can make 10-bit HEVC here,
// from this account (a Windows service can behave differently).
func (t *Tools) TryIntel(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	args := append([]string{"-f", "lavfi", "-i", "testsrc2=s=1280x720:r=24:d=2"}, Encoder{Intel, 24}.args()...)
	return ignoreWarnings(t.run(ctx, nil, nil, append(args, "-f", "null", "-")...))
}

// HasScorer checks this FFmpeg can score picture quality.
func (t *Tools) HasScorer(ctx context.Context) bool {
	b, err := t.command(ctx, t.FFmpeg, "-hide_banner", "-filters").Output()
	return err == nil && bytes.Contains(b, []byte("libvmaf"))
}
func (t *Tools) Version(ctx context.Context) string {
	b, _ := t.command(ctx, t.FFmpeg, "-version").Output()
	f := strings.Fields(string(b))
	if len(f) > 2 {
		return f[2]
	}
	return ""
}
