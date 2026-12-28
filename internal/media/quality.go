package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Score is how a test version compares with the original.
type Score struct {
	Q      int     `json:"q"`
	VMAF   float64 `json:"vmaf"`   // average, 0-100
	Worst  float64 `json:"worst"`  // 95% of frames are better than this
	Detail float64 `json:"detail"` // % of fine detail and grain kept, in the worst sample
	Rate   float64 `json:"rate"`   // picture bits per second
}

// Pass reports whether the picture is good enough, and why not.
func (s Score) Pass(r Rules, floor float64) (bool, string) {
	switch {
	case s.VMAF < r.MinVMAF:
		return false, "picture score"
	case s.Worst < r.MinWorst:
		return false, "worst moments"
	case s.Detail < r.MinDetail:
		return false, "lost grain or fine detail"
	case s.Rate < floor:
		return false, "too little data to be safe"
	}
	return true, ""
}

type TestResult struct {
	Best   *Score  `json:"best,omitempty"`
	Tried  []Score `json:"tried"`
	Reason string  `json:"reason,omitempty"` // why nothing passed
	Frames int     `json:"frames"`           // before/after pictures saved
}

const sampleSec = 8.0

// sampleTimes spreads short clips across the film, avoiding titles and credits.
func sampleTimes(dur float64) []float64 {
	if dur <= sampleSec*2 {
		return []float64{0}
	}
	n := 5
	if dur < 600 {
		n = 3
	}
	out := make([]float64, n)
	for i := range out {
		out[i] = dur * (0.10 + 0.78*float64(i)/float64(n-1))
		out[i] = min(out[i], dur-sampleSec-1)
	}
	return out
}

// Test finds the smallest setting that still passes, using the very encoder
// that will do the real job. Before/after pictures land in picDir.
func (t *Tools) Test(ctx context.Context, h *Holder, src string, in Info, kind string, r Rules, work, picDir string, progress func(float64)) (*TestResult, error) {
	times := sampleTimes(in.Duration)
	length := min(sampleSec, in.Duration)
	var refs []string
	defer func() {
		for _, f := range refs {
			_ = os.Remove(f)
		}
	}()
	steps, done := float64(len(times)*6), 0.0
	tick := func() { done++; progress(min(done/steps, 0.99)) }
	pix := "yuv420p"
	if in.Depth > 8 {
		pix = "yuv420p10le"
	}
	for i, at := range times {
		ref := filepath.Join(work, fmt.Sprintf("ref%d.mkv", i))
		refs = append(refs, ref)
		args, skip := clipIn(src, at, length)
		if skip > 0 {
			args = append(args, "-ss", fsec(skip))
		}
		err := t.run(ctx, h, nil, append(args, "-map", fmt.Sprintf("0:%d", in.VideoIndex), "-an", "-sn", "-dn",
			"-pix_fmt", pix, "-c:v", "libx264", "-preset", "ultrafast", "-qp", "0", "-fps_mode", "passthrough", ref)...)
		if err = ignoreWarnings(err); err != nil {
			return nil, err
		}
		tick()
	}
	res := &TestResult{Tried: []Score{}}
	floor := Floor(in)
	try := func(q int) (Score, error) {
		s, err := t.score(ctx, h, refs, Encoder{kind, q}, work, "", tick)
		if err == nil {
			res.Tried = append(res.Tried, s)
		}
		return s, err
	}
	lo, hi := Range(kind)
	var best *Score
	why := ""
	for lo <= hi {
		mid := (lo + hi) / 2
		s, err := try(mid)
		if err != nil {
			return nil, err
		}
		if ok, reason := s.Pass(r, floor); ok {
			best = &s
			lo = mid + 1
		} else {
			why = reason
			hi = mid - 1
		}
	}
	sort.Slice(res.Tried, func(i, j int) bool { return res.Tried[i].Q < res.Tried[j].Q })
	if best == nil {
		res.Reason = "Couldn't be made smaller without spoiling it (" + why + ")"
		return res, nil
	}
	res.Best = best
	if picDir != "" {
		if err := os.MkdirAll(picDir, 0o755); err != nil {
			return nil, err
		}
		if _, err := t.score(ctx, h, refs, Encoder{kind, best.Q}, work, picDir, nil); err != nil {
			return nil, err
		}
		res.Frames = len(refs)
	}
	progress(1)
	return res, nil
}

// score encodes every sample at one setting and measures it. With picDir set
// it saves a before and after picture from each sample instead of measuring.
func (t *Tools) score(ctx context.Context, h *Holder, refs []string, e Encoder, work, picDir string, tick func()) (Score, error) {
	s := Score{Q: e.Q, Detail: 100}
	var frames []float64
	var bytes, secs float64
	dist := filepath.Join(work, "try.mkv")
	defer os.Remove(dist)
	for i, ref := range refs {
		args := append([]string{"-i", ref, "-map", "0:v:0"}, e.args()...)
		var sec float64
		if err := ignoreWarnings(t.run(ctx, h, func(x float64, _ int64) { sec = max(sec, x) }, append(args, "-fps_mode", "passthrough", dist)...)); err != nil {
			return s, err
		}
		if picDir != "" {
			for name, f := range map[string]string{"before": ref, "after": dist} {
				out := filepath.Join(picDir, fmt.Sprintf("%s%d.jpg", name, i))
				if err := ignoreWarnings(t.run(ctx, h, nil, "-ss", "2", "-i", f, "-frames:v", "1", "-pix_fmt", "yuvj420p", "-q:v", "2", "-update", "1", out)); err != nil {
					return s, err
				}
			}
			continue
		}
		st, err := os.Stat(dist)
		if err != nil {
			return s, err
		}
		bytes += float64(st.Size())
		secs += sec
		v, err := t.vmaf(ctx, h, ref, dist, work)
		if err != nil {
			return s, err
		}
		frames = append(frames, v...)
		d, err := t.detail(ctx, ref, dist)
		if err != nil {
			return s, err
		}
		s.Detail = min(s.Detail, d)
		if tick != nil {
			tick()
		}
	}
	if picDir != "" {
		return s, nil
	}
	if len(frames) == 0 || secs <= 0 {
		return s, errors.New("the quality test produced no frames")
	}
	s.VMAF, s.Worst = meanAndLow(frames)
	s.Rate = bytes * 8 / secs
	return s, nil
}

func meanAndLow(f []float64) (mean, low float64) {
	f = append([]float64{}, f...)
	sort.Float64s(f)
	for _, x := range f {
		mean += x
	}
	return round1(mean / float64(len(f))), round1(f[len(f)*5/100])
}

func (t *Tools) vmaf(ctx context.Context, h *Holder, ref, dist, work string) ([]float64, error) {
	// A plain file name with the work folder as the current directory avoids
	// Windows drive colons inside FFmpeg's filter text.
	log := "vmaf.json"
	defer os.Remove(filepath.Join(work, log))
	f := "[0:v]setpts=N,format=yuv420p10le[d];[1:v]setpts=N,format=yuv420p10le[r];[d][r]libvmaf=log_fmt=json:log_path=" + log + ":n_threads=4:n_subsample=3"
	c := t.command(ctx, t.FFmpeg, "-hide_banner", "-nostdin", "-v", "error", "-i", dist, "-i", ref, "-lavfi", f, "-f", "null", "-")
	c.Dir = work
	var errOut tail
	c.Stderr = &errOut
	if err := startWait(c, h); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the quality scorer failed: %s", lastLines(errOut.String(), 2))
	}
	b, err := os.ReadFile(filepath.Join(work, log))
	if err != nil {
		return nil, err
	}
	var o struct {
		Frames []struct {
			Metrics struct {
				VMAF float64 `json:"vmaf"`
			} `json:"metrics"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return nil, err
	}
	out := make([]float64, 0, len(o.Frames))
	for _, x := range o.Frames {
		out = append(out, x.Metrics.VMAF)
	}
	return out, nil
}

func startWait(c *exec.Cmd, h *Holder) error {
	if err := c.Start(); err != nil {
		return err
	}
	if h != nil {
		h.set(c.Process)
		defer h.set(nil)
	}
	return c.Wait()
}

// output runs a command that can be paused, and returns what it printed.
func output(c *exec.Cmd, h *Holder) ([]byte, error) {
	var out bytes.Buffer
	c.Stdout = &out
	err := startWait(c, h)
	return out.Bytes(), err
}

const dw, dh = 640, 360

// detail compares fine texture (film grain, skin, fabric), which the picture
// score is known to forgive. 100 = all of it is still there.
func (t *Tools) detail(ctx context.Context, ref, dist string) (float64, error) {
	a, err := t.texture(ctx, ref)
	if err != nil {
		return 0, err
	}
	b, err := t.texture(ctx, dist)
	if err != nil {
		return 0, err
	}
	if a < 0.8 { // flat picture: nothing to lose
		return 100, nil
	}
	return round1(min(100, 100*b/a)), nil
}

func (t *Tools) texture(ctx context.Context, f string) (float64, error) {
	c := t.command(ctx, t.FFmpeg, "-hide_banner", "-nostdin", "-v", "error", "-i", f, "-vf",
		fmt.Sprintf("select='not(mod(n,24))',crop=min(iw\\,%d):min(ih\\,%d),pad=%d:%d,format=gray", dw, dh, dw, dh), "-fps_mode", "passthrough", "-f", "rawvideo", "-")
	raw, err := c.Output()
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errors.New("couldn't compare fine detail")
	}
	var sum float64
	var n int
	for off := 0; off+dw*dh <= len(raw); off += dw * dh {
		p := raw[off : off+dw*dh]
		for y := 1; y < dh-1; y++ {
			for x := 1; x < dw-1; x++ {
				i := y*dw + x
				sum += math.Abs(float64(4*int(p[i]) - int(p[i-1]) - int(p[i+1]) - int(p[i-dw]) - int(p[i+dw])))
			}
		}
		n += (dw - 2) * (dh - 2)
	}
	if n == 0 {
		return 0, errors.New("no frames to compare")
	}
	return sum / float64(n), nil
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }
func fsec(f float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", f), "0"), ".")
}
