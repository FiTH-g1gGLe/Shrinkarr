package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func film(codec string, mbps float64, w, h int) (Info, int64) {
	in := Info{Codec: codec, Width: w, Height: h, FPS: 24, Duration: 7200, VideoRate: mbps * 1e6, Audio: []Audio{{Codec: "ac3", Channels: 6, Rate: 6.4e5}}}
	return in, int64((mbps*1e6 + 6.4e5) * 7200 / 8)
}

func TestDecide(t *testing.T) {
	for _, c := range []struct {
		name, codec string
		mbps        float64
		w, h        int
		mod         func(*Info)
		want        string
	}{
		{"remux", "h264", 28, 1920, 1080, nil, Convert}, {"widescreen", "h264", 28, 1920, 800, nil, Convert},
		{"web", "h264", 6, 1920, 1080, nil, Leave}, {"hevc", "hevc", 28, 1920, 1080, nil, Leave}, {"4k", "h264", 60, 3840, 2160, nil, Leave},
		{"hdr", "h264", 28, 1920, 1080, func(i *Info) { i.HDR = "HDR10" }, Leave}, {"ours", "h264", 28, 1920, 1080, func(i *Info) { i.Ours = true }, Leave},
		{"interlaced", "mpeg2video", 20, 1920, 1080, func(i *Info) { i.Interlaced = true }, Look}, {"broken", "", 0, 0, 0, func(i *Info) { i.Err = "bad" }, Look},
		{"dvd rip", "mpeg4", 1.2, 640, 360, nil, Leave}, {"720p", "h264", 12, 1280, 720, nil, Convert},
	} {
		in, size := film(c.codec, c.mbps, c.w, c.h)
		if c.mod != nil {
			c.mod(&in)
		}
		if v := Decide(in, size, DefaultRules()); v.Action != c.want || v.Action == Convert && (v.EstSize <= 0 || v.EstSize >= size) {
			t.Errorf("%s: %+v", c.name, v)
		}
	}
}

func testTools(t *testing.T) *Tools {
	tl, err := FindTools(os.Getenv("SHRINKARR_FFMPEG"))
	if err != nil {
		t.Skip(err)
	}
	if !tl.HasScorer(context.Background()) {
		t.Skip("this FFmpeg can't score quality")
	}
	return tl
}

func TestConvertRealFile(t *testing.T) {
	tl := testTools(t)
	dir := t.TempDir()
	srt := filepath.Join(dir, "a.srt")
	os.WriteFile(srt, []byte("1\n00:00:01,000 --> 00:00:03,000\nHello\n"), 0o644)
	src := filepath.Join(dir, "Big & Loud – Café (2020).mkv")
	o, err := exec.Command(tl.FFmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=640x360:r=24:d=12,noise=alls=6:allf=t", "-f", "lavfi", "-i", "sine=d=12", "-i", srt,
		"-map", "0", "-map", "1", "-map", "2", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "8", "-c:a", "flac", "-ac", "6", "-metadata:s:a:0", "language=eng", src).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, o)
	}
	ctx := context.Background()
	st, _ := os.Stat(src)
	in := tl.Probe(ctx, src, st.Size())
	if in.Err != "" || len(in.Subs) != 1 || !NeedsDolby(in) {
		t.Fatalf("%+v", in)
	}
	r := DefaultRules()
	r.MinVMAF, r.MinWorst, r.MinDetail = 85, 70, 20
	h := &Holder{}
	res, err := tl.Test(ctx, h, src, in, Software, r, dir, filepath.Join(dir, "pics"), func(float64) {})
	if err != nil || res.Best == nil || res.Frames != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	t.Logf("tried %+v, best %+v", res.Tried, *res.Best)
	// Better settings must score at least as well: proves frames line up.
	if f, l := res.Tried[0], res.Tried[len(res.Tried)-1]; len(res.Tried) > 1 && (f.VMAF < l.VMAF || f.Rate < l.Rate) {
		t.Errorf("scores are the wrong way round: %+v", res.Tried)
	}
	dst := filepath.Join(dir, "out.mkv")
	frames, err := tl.Convert(ctx, h, src, dst, in, Encoder{Software, res.Best.Q}, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	nst, _ := os.Stat(dst)
	n, err := tl.Check(ctx, h, dst, nst.Size(), in, frames, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	if nst.Size() >= st.Size() || len(n.Audio) != 2 || n.Audio[0].Codec != "flac" || n.Audio[1].Codec != "eac3" || n.Audio[1].Lang != "eng" || n.Depth != 10 {
		t.Fatalf("%d -> %d %+v", st.Size(), nst.Size(), n)
	}
	// A cut-off file must fail the check.
	b, _ := os.ReadFile(dst)
	os.WriteFile(dst, b[:len(b)*2/3], 0o644)
	if _, err := tl.Check(ctx, h, dst, int64(len(b)*2/3), in, frames, func(float64) {}); err == nil {
		t.Fatal("a damaged file passed")
	}
	// Impossible targets leave the film alone, with a reason.
	r.MinVMAF, r.MinDetail = 99, 95
	if res, err := tl.Test(ctx, h, src, in, Software, r, dir, "", func(float64) {}); err != nil || res.Best == nil && !strings.Contains(res.Reason, "spoiling") {
		t.Fatalf("%+v %v", res, err)
	}
}
