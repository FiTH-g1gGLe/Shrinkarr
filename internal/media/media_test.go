package media

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
		if v := Decide(in, size, DefaultRules(), PlanTracks(in, true)); v.Action != c.want || v.Action == Convert && (v.EstSize <= 0 || v.EstSize >= size) {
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
	if in.Err != "" || len(in.Subs) != 1 || !NeedsDolby(in.Audio) {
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
	frames, err := tl.Convert(ctx, h, src, dst, in, PlanTracks(in, true), true, Encoder{Software, res.Best.Q}, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	nst, _ := os.Stat(dst)
	n, err := tl.Check(ctx, h, src, dst, nst.Size(), in, PlanTracks(in, true), frames, func(float64) {})
	if err != nil {
		t.Fatal(err)
	}
	if nst.Size() >= st.Size() || len(n.Audio) != 2 || n.Audio[0].Codec != "flac" || n.Audio[1].Codec != "eac3" || n.Audio[1].Lang != "eng" || n.Depth != 10 {
		t.Fatalf("%d -> %d %+v", st.Size(), nst.Size(), n)
	}
	// A cut-off file must fail the check.
	b, _ := os.ReadFile(dst)
	os.WriteFile(dst, b[:len(b)*2/3], 0o644)
	if _, err := tl.Check(ctx, h, src, dst, int64(len(b)*2/3), in, PlanTracks(in, true), frames, func(float64) {}); err == nil {
		t.Fatal("a damaged file passed")
	}
	// Impossible targets leave the film alone, with a reason.
	r.MinVMAF, r.MinDetail = 99, 95
	if res, err := tl.Test(ctx, h, src, in, Software, r, dir, "", func(float64) {}); err != nil || res.Best == nil && !strings.Contains(res.Reason, "spoiling") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPlanTracks(t *testing.T) {
	au := func(i int, codec, lang, title string, ch int) Audio {
		return Audio{Index: i, Codec: codec, Lang: lang, Title: title, Channels: ch, Rate: 5e5}
	}
	hd := au(1, "truehd", "eng", "", 8)
	ac3, fr := au(2, "ac3", "eng", "", 6), au(3, "ac3", "fre", "", 6)
	com, ad := au(4, "ac3", "eng", "Director's Commentary", 2), au(5, "aac", "eng", "Audio Description", 2)
	ja, plain := au(6, "flac", "jpn", "", 2), au(7, "ac3", "", "", 6)
	ja.Default = true
	sEng, sFr := Sub{Index: 10, Codec: "subrip", Lang: "eng"}, Sub{Index: 11, Codec: "subrip", Lang: "fre", Default: true}
	sForced, sSDH := Sub{Index: 12, Codec: "subrip", Lang: "eng", Forced: true}, Sub{Index: 13, Codec: "subrip", Lang: "eng", Title: "English SDH"}
	sUnd := Sub{Index: 14, Codec: "hdmv_pgs_subtitle"}
	for _, c := range []struct {
		name   string
		a      []Audio
		s      []Sub
		wantA  []int
		wantS  []int
		on     int
		work   bool
		noEng  bool
		unsure bool
	}{
		{"blu-ray", []Audio{fr, hd, ac3, com, ad}, []Sub{sFr, sEng, sForced}, []int{1, 2}, []int{10, 12}, 1, true, false, false},
		{"already clean", []Audio{ac3}, []Sub{sEng}, []int{2}, []int{10}, -1, false, false, false},
		{"dubbed anime", []Audio{ja, ac3}, []Sub{sEng}, []int{2}, []int{10}, -1, true, false, false},
		{"foreign, no dub", []Audio{ja, fr}, []Sub{sFr, sSDH, sEng}, []int{6, 3}, []int{13, 10}, 1, true, true, false},
		{"foreign, foreign subs only", []Audio{ja}, []Sub{sFr}, []int{6}, []int{11}, -1, false, true, false},
		{"foreign, subs not switched on", []Audio{ja}, []Sub{sEng}, []int{6}, []int{10}, 0, true, true, false},
		{"only commentary in English", []Audio{ja, com}, nil, []int{6, 4}, nil, -1, false, true, false},
		{"unlabelled", []Audio{plain, fr}, []Sub{sUnd}, []int{7, 3}, []int{14}, -1, false, false, true},
		{"English and unlabelled", []Audio{plain, ac3, fr}, []Sub{sUnd}, []int{2, 7}, []int{14}, -1, true, false, false},
		{"silent", nil, nil, nil, nil, -1, false, false, false},
	} {
		in := Info{Audio: c.a, Subs: c.s, Duration: 100}
		p := PlanTracks(in, true)
		var ga, gs []int
		for _, x := range p.Audio {
			ga = append(ga, x.Index)
		}
		for _, x := range p.Subs {
			gs = append(gs, x.Index)
		}
		if !slices.Equal(ga, c.wantA) || !slices.Equal(gs, c.wantS) || p.SubsOn != c.on || p.Work() != c.work || p.NoEnglish != c.noEng || p.Unsure != c.unsure {
			t.Errorf("%s: sound %v subs %v on %d work %v noEng %v unsure %v", c.name, ga, gs, p.SubsOn, p.Work(), p.NoEnglish, p.Unsure)
		}
		if len(c.a) > 0 && len(ga) == 0 {
			t.Errorf("%s: left silent", c.name)
		}
		if off := PlanTracks(in, false); off.Work() || len(off.Audio) != len(c.a) || len(off.Subs) != len(c.s) {
			t.Errorf("%s: changed something while switched off", c.name)
		}
	}
	dub := PlanTracks(Info{Audio: []Audio{ja, ac3}}, true)
	if !dub.LosesOriginal("Japanese") || dub.LosesOriginal("English") || !dub.LosesOriginal("") {
		t.Error("wrong idea of which films lose their own language")
	}
}

// Removing tracks must leave the picture and the kept sound bit for bit the same.
func TestTidyRealFile(t *testing.T) {
	tl := testTools(t)
	dir, ctx, h := t.TempDir(), context.Background(), &Holder{}
	srt := filepath.Join(dir, "a.srt")
	os.WriteFile(srt, []byte("1\n00:00:01,000 --> 00:00:03,000\nHello\n"), 0o644)
	for _, c := range []struct{ ext, sub, v string }{{".mkv", "srt", "libx264"}, {".mp4", "mov_text", "libx264"}, {".ts", "", "libx264"}, {".avi", "", "mpeg4"}} {
		src, dst := filepath.Join(dir, "in"+c.ext), filepath.Join(dir, "out.mkv")
		args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=s=640x360:r=24:d=8", "-f", "lavfi", "-i", "sine=300:d=8", "-f", "lavfi", "-i", "sine=600:d=8", "-i", srt, "-map", "0", "-map", "1", "-map", "2"}
		if c.sub != "" {
			args = append(args, "-map", "3", "-map", "3", "-c:s", c.sub, "-metadata:s:s:0", "language=fre", "-metadata:s:s:1", "language=eng")
		}
		args = append(args, "-c:v", c.v, "-pix_fmt", "yuv420p", "-c:a", "ac3", "-metadata:s:a:0", "language=fre", "-metadata:s:a:1", "language=eng", src)
		if o, err := exec.Command(tl.FFmpeg, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, o)
		}
		st, _ := os.Stat(src)
		in := tl.Probe(ctx, src, st.Size())
		if c.ext == ".avi" { // AVI has nowhere to keep languages
			for i := range in.Audio {
				in.Audio[i].Lang = []string{"fre", "eng"}[i]
			}
		}
		p := PlanTracks(in, true)
		if !p.Work() || len(p.Audio) != 1 {
			t.Fatalf("%s %+v", c.ext, p)
		}
		if err := tl.TidyFile(ctx, h, src, dst, in, p, func(float64) {}); err != nil {
			t.Fatalf("%s: %v", c.ext, err)
		}
		nst, _ := os.Stat(dst)
		if c.ext == ".avi" {
			p.Audio[0].Lang = ""
		}
		n, err := tl.CheckTidy(ctx, h, src, dst, nst.Size(), in, p, func(float64) {})
		if err != nil {
			t.Fatalf("%s: %v", c.ext, err)
		}
		same, err := tl.SameTracks(ctx, h, src, dst, in, n, p, func(float64) {})
		if err != nil || !same && (c.ext == ".mkv" || c.ext == ".mp4") {
			t.Errorf("%s: not identical (%v)", c.ext, err)
		}
		t.Logf("%s identical=%v", c.ext, same)
		if c.sub != "" && (len(n.Subs) != 1 || n.Subs[0].Lang != "eng" || n.Subs[0].Default || !n.Audio[0].Default) {
			t.Errorf("%s: %+v", c.ext, n)
		}
		if PlanTracks(n, true).Work() && c.ext != ".avi" {
			t.Errorf("%s: would tidy it again", c.ext)
		}
		// The wrong track, or a damaged copy, must be caught.
		bad := p
		bad.Audio = []Audio{in.Audio[0]}
		if same, _ := tl.SameTracks(ctx, h, src, dst, in, n, bad, func(float64) {}); same {
			t.Errorf("%s: the wrong soundtrack passed", c.ext)
		}
		b, _ := os.ReadFile(dst)
		os.WriteFile(dst, b[:len(b)*2/3], 0o644)
		if _, err := tl.CheckTidy(ctx, h, src, dst, int64(len(b)*2/3), in, p, func(float64) {}); err == nil {
			t.Errorf("%s: a damaged file passed", c.ext)
		}
	}
}

// The finished picture is compared in several places, whatever the container
// did to the timing, and the wrong or a spoiled picture is caught.
func TestCompareFinished(t *testing.T) {
	tl := testTools(t)
	dir, ctx, h := t.TempDir(), context.Background(), &Holder{}
	mk := func(name string, args ...string) (string, Info) {
		p := filepath.Join(dir, name)
		if o, err := exec.Command(tl.FFmpeg, append(append([]string{"-v", "error", "-y"}, args...), p)...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", name, err, o)
		}
		st, _ := os.Stat(p)
		return p, tl.Probe(ctx, p, st.Size())
	}
	base := []string{"-f", "lavfi", "-i", "testsrc2=s=640x360:r=24000/1001:d=30", "-f", "lavfi", "-i", "sine=d=30"}
	for _, ext := range []string{".mkv", ".mp4", ".ts"} {
		src, in := mk("src"+ext, append(base, "-c:v", "libx264", "-crf", "12", "-pix_fmt", "yuv420p", "-c:a", "ac3")...)
		good, gi := mk("good.mkv", "-i", src, "-c:v", "libx265", "-crf", "18", "-x265-params", "log-level=error", "-c:a", "copy", "-fps_mode", "passthrough")
		f, err := tl.Compare(ctx, h, src, good, in, gi, dir, func(float64) {})
		if err != nil || !f.Good(DefaultRules()) || f.Spots != 4 {
			t.Errorf("%s: a good file failed: %+v %v", ext, f, err)
		}
		t.Logf("%s good %+v", ext, f)
		late, li := mk("late.mkv", "-i", good, "-c", "copy", "-output_ts_offset", "0.12") // starts later
		if f, err := tl.Compare(ctx, h, src, late, in, li, dir, func(float64) {}); err != nil || !f.Good(DefaultRules()) {
			t.Errorf("%s: a shifted file failed: %+v %v", ext, f, err)
		}
		soft, si := mk("soft.mkv", "-i", src, "-c:v", "libx265", "-crf", "44", "-x265-params", "log-level=error", "-c:a", "copy")
		if f, err := tl.Compare(ctx, h, src, soft, in, si, dir, func(float64) {}); err == nil && f.Good(DefaultRules()) {
			t.Errorf("%s: a poor file passed: %+v", ext, f)
		}
		wrong, wi := mk("wrong.mkv", "-i", src, "-vf", "hflip,negate", "-c:v", "libx264", "-c:a", "copy")
		if _, err := tl.Compare(ctx, h, src, wrong, in, wi, dir, func(float64) {}); !errors.Is(err, ErrMismatch) {
			t.Errorf("%s: the wrong picture gave %v", ext, err)
		}
		if ext == ".mkv" {
			if err := tl.Clips(ctx, h, src, good, in, gi, filepath.Join(dir, "clips")); err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{"before.mp4", "after.mp4"} {
				st, _ := os.Stat(filepath.Join(dir, "clips", n))
				if c := tl.Probe(ctx, filepath.Join(dir, "clips", n), st.Size()); c.Codec != "h264" || c.Duration < 9 || len(c.Audio) != 1 {
					t.Errorf("%s: %+v", n, c)
				}
			}
		}
	}
}

// A subtitle that runs past the end makes a file look longer than it is, and
// start times are only estimates. Neither is damage.
func TestOddTimings(t *testing.T) {
	tl := testTools(t)
	dir, ctx, h := t.TempDir(), context.Background(), &Holder{}
	srt := filepath.Join(dir, "a.srt")
	os.WriteFile(srt, []byte("1\n00:00:01,000 --> 00:00:03,000\nHello\n\n2\n00:00:50,000 --> 00:01:10,000\nLate\n"), 0o644)
	src, dst := filepath.Join(dir, "in.mkv"), filepath.Join(dir, "out.mkv")
	if o, err := exec.Command(tl.FFmpeg, "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=s=640x360:r=24:d=30", "-f", "lavfi", "-i", "anoisesrc=d=30:a=0.2", "-i", srt, "-map", "0", "-map", "1", "-map", "1", "-map", "2",
		"-c:v", "libx264", "-c:a", "ac3", "-metadata:s:a:0", "language=eng", "-metadata:s:a:1", "language=fre", "-metadata:s:s:0", "language=fre", src).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	st, _ := os.Stat(src)
	in := tl.Probe(ctx, src, st.Size())
	claimed := in.Duration
	in.Duration = tl.Length(ctx, src, in)
	if claimed < 60 || math.Abs(in.Duration-30) > 0.5 {
		t.Fatalf("claims %.1f, really %.1f", claimed, in.Duration)
	}
	p := PlanTracks(in, true)
	if err := tl.TidyFile(ctx, h, src, dst, in, p, func(float64) {}); err != nil {
		t.Fatal(err)
	}
	nst, _ := os.Stat(dst)
	if _, err := tl.CheckTidy(ctx, h, src, dst, nst.Size(), in, p, func(float64) {}); err != nil {
		t.Fatal(err)
	}
	// A wrong estimate of where the sound starts is overruled...
	odd, op := in, p
	op.Audio = []Audio{p.Audio[0]}
	op.Audio[0].Start += 2.6
	if _, err := tl.CheckTidy(ctx, h, src, dst, nst.Size(), odd, op, func(float64) {}); err != nil {
		t.Fatal(err)
	}
	// ...but sound that has really moved isn't.
	late := filepath.Join(dir, "late.mkv")
	if o, err := exec.Command(tl.FFmpeg, "-v", "error", "-y", "-i", dst, "-itsoffset", "1.5", "-i", dst, "-map", "0:v", "-map", "1:a", "-map_metadata", "0", "-c", "copy", late).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	lst, _ := os.Stat(late)
	if _, err := tl.CheckTidy(ctx, h, src, late, lst.Size(), in, p, func(float64) {}); err == nil || !strings.Contains(err.Error(), "sound moved") {
		t.Fatalf("late sound gave %v", err)
	}
}
