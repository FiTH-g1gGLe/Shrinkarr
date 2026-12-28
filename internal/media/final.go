package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// Final is how the finished file's picture compares with the original.
type Final struct {
	Spots int     `json:"spots"` // places compared
	VMAF  float64 `json:"vmaf"`  // average
	Low   float64 `json:"low"`   // the worst place
	At    float64 `json:"at"`    // where that is, in seconds
}

// ErrMismatch means the finished picture isn't the same film at all, or is
// badly damaged: nothing a higher quality setting would fix.
var ErrMismatch = errors.New("the finished picture doesn't match the original")

// Good reports whether the finished file is as good as the test promised. A
// little slack is allowed, because these are places the test never looked at.
func (f Final) Good(r Rules) bool { return f.VMAF >= r.MinVMAF-1.5 && f.Low >= r.MinVMAF-6 }

const (
	finalSpots = 8
	finalSec   = 5.0
	tw, th     = 64, 36
	maxLag     = 12 // frames
)

// finalTimes are spread through the whole film, in between the tested samples.
func finalTimes(dur float64) []float64 {
	if dur <= finalSec*2 {
		return []float64{0}
	}
	n := finalSpots
	if dur < 600 {
		n = 4
	}
	out := make([]float64, n)
	for i := range out {
		out[i] = min(dur*(float64(i)+0.35)/float64(n), dur-finalSec-1)
	}
	return out
}

// Compare scores the finished file against the original in several places.
func (t *Tools) Compare(ctx context.Context, h *Holder, src, dst string, old, now Info, work string, progress func(float64)) (Final, error) {
	times := finalTimes(old.Duration)
	f := Final{Spots: len(times), Low: 100}
	for i, at := range times {
		v, err := t.compareAt(ctx, h, src, dst, old, now, work, at)
		if err != nil {
			return f, err
		}
		f.VMAF += v / float64(len(times))
		if v < f.Low {
			f.Low, f.At = v, at
		}
		progress(float64(i+1) / float64(len(times)))
	}
	f.VMAF, f.Low = round1(f.VMAF), round1(f.Low)
	if f.Low < 50 {
		return f, fmt.Errorf("%w around %d:%02d:%02d", ErrMismatch, int(f.At)/3600, int(f.At)/60%60, int(f.At)%60)
	}
	return f, nil
}

// clipIn opens a file at a moment. Broadcast-style files can't be entered
// accurately, so those start well before it: skip is how much to throw away.
func clipIn(path string, at, sec float64) (args []string, skip float64) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts", ".m2ts", ".mts", ".mpg", ".mpeg", ".vob":
		skip = min(at, 20)
	}
	args = []string{"-t", fsec(sec + skip), "-i", "file:" + path}
	if at > skip {
		args = append([]string{"-ss", fsec(at - skip)}, args...)
	}
	return args, skip
}

func (t *Tools) compareAt(ctx context.Context, h *Holder, src, dst string, old, now Info, work string, at float64) (float64, error) {
	sec := min(finalSec, old.Duration)
	a, err := t.thumbs(ctx, h, src, old.VideoIndex, at, sec)
	if err != nil {
		return 0, err
	}
	b, err := t.thumbs(ctx, h, dst, now.VideoIndex, at, sec)
	if err != nil {
		return 0, err
	}
	// Seeking can land a frame or two apart in different containers, so line
	// the two up first.
	k := lag(a, b)
	const log = "final.json"
	defer os.Remove(filepath.Join(work, log))
	da, ds := clipIn(dst, at, sec)
	sa, ss := clipIn(src, at, sec)
	args := append(append([]string{"-hide_banner", "-nostdin", "-v", "error"}, da...), sa...)
	fl := fmt.Sprintf("[0:%d]trim=start=%s,trim=start_frame=%d,settb=1/24,setpts=N,format=yuv420p10le[d];[1:%d]trim=start=%s,trim=start_frame=%d,settb=1/24,setpts=N,format=yuv420p10le[r];[d][r]libvmaf=log_fmt=json:log_path=%s:n_threads=4:n_subsample=3:shortest=1",
		now.VideoIndex, trimAt(ds), max(k, 0), old.VideoIndex, trimAt(ss), max(-k, 0), log)
	c := t.command(ctx, t.FFmpeg, append(args, "-lavfi", fl, "-f", "null", "-")...)
	c.Dir = work
	var errOut tail
	c.Stderr = &errOut
	if err := startWait(c, h); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("couldn't compare the finished picture: %s", lastLines(errOut.String(), 2))
	}
	raw, err := os.ReadFile(filepath.Join(work, log))
	if err != nil {
		return 0, err
	}
	var o struct {
		Pooled struct {
			VMAF struct {
				Mean float64 `json:"mean"`
			} `json:"vmaf"`
		} `json:"pooled_metrics"`
		Frames []json.RawMessage `json:"frames"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return 0, err
	}
	if len(o.Frames) == 0 {
		return 0, errors.New("couldn't compare the finished picture: no frames")
	}
	return o.Pooled.VMAF.Mean, nil
}

// trimAt is a hair early, so rounding never drops the first frame.
func trimAt(skip float64) string { return fsec(max(skip-0.005, 0)) }

// thumbs reads tiny grey copies of the frames.
func (t *Tools) thumbs(ctx context.Context, h *Holder, path string, stream int, at, sec float64) ([][]byte, error) {
	in, skip := clipIn(path, at, sec)
	args := append([]string{"-hide_banner", "-nostdin", "-v", "error"}, in...)
	c := t.command(ctx, t.FFmpeg, append(args, "-map", fmt.Sprintf("0:%d", stream), "-vf", fmt.Sprintf("trim=start=%s,scale=%d:%d:flags=area,format=gray", trimAt(skip), tw, th), "-fps_mode", "passthrough", "-f", "rawvideo", "-")...)
	raw, err := output(c, h)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("couldn't read the picture back to compare it")
	}
	var out [][]byte
	for i := 0; i+tw*th <= len(raw); i += tw * th {
		out = append(out, raw[i:i+tw*th])
	}
	if len(out) == 0 {
		return nil, errors.New("couldn't read the picture back to compare it")
	}
	return out, nil
}

// lag is how many frames later the same moment comes in b than in a.
func lag(a, b [][]byte) int {
	best, low := 0, math.Inf(1)
	for n := 0; n <= 2*maxLag; n++ { // 0, 1, -1, 2, -2, ...
		k := (n + 1) / 2
		if n%2 == 0 {
			k = -k
		}
		var sum, cnt float64
		for i := range a {
			if j := i + k; j >= 0 && j < len(b) {
				for p := range a[i] {
					sum += math.Abs(float64(a[i][p]) - float64(b[j][p]))
				}
				cnt++
			}
		}
		if cnt < min(float64(len(a)), float64(len(b)))/2 {
			continue
		}
		if d := sum / cnt; d < low*0.9-0.005 { // stay put unless it's clearly better
			best, low = k, d
		}
	}
	return best
}

const clipSec = 10.0

// Clips makes short before and after clips that any phone can play, with
// sound, from a third of the way in.
func (t *Tools) Clips(ctx context.Context, h *Holder, src, dst string, old, now Info, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	at := max(0, min(old.Duration/3, old.Duration-clipSec-1))
	one := func(path string, in Info, audio []Audio, name string) error {
		args, skip := clipIn(path, at, min(clipSec, old.Duration))
		if skip > 0 {
			args = append(args, "-ss", fsec(skip))
		}
		args = append(args, "-map", fmt.Sprintf("0:%d", in.VideoIndex))
		if len(audio) > 0 {
			args = append(args, "-map", fmt.Sprintf("0:%d", mainAudio(audio).Index), "-c:a", "aac", "-ac", "2", "-b:a", "160k")
		}
		args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "17", "-pix_fmt", "yuv420p", "-map_metadata", "-1", "-map_chapters", "-1", "-movflags", "+faststart", "-f", "mp4", filepath.Join(dir, name))
		return ignoreWarnings(t.run(ctx, h, nil, args...))
	}
	if err := one(src, old, old.Audio, "before.mp4"); err != nil {
		return err
	}
	return one(dst, now, now.Audio, "after.mp4")
}
