package media

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// EncodeArgs builds the real conversion: new picture, everything else copied.
func EncodeArgs(src, dst string, in Info, e Encoder) []string {
	a := []string{"-fflags", "+genpts", "-i", "file:" + src, "-map", fmt.Sprintf("0:%d", in.VideoIndex)}
	for _, x := range in.Audio {
		a = append(a, "-map", fmt.Sprintf("0:%d", x.Index))
	}
	dolby := NeedsDolby(in)
	if dolby {
		a = append(a, "-map", fmt.Sprintf("0:%d", mainAudio(in).Index))
	}
	for _, x := range in.Subs {
		a = append(a, "-map", fmt.Sprintf("0:%d", x.Index))
	}
	a = append(a, "-map", "0:t?", "-map_metadata", "0", "-map_chapters", "0", "-c", "copy")
	a = append(a, e.args()...)
	a = append(a, "-fps_mode", "passthrough")
	if dolby {
		m, n := mainAudio(in), len(in.Audio)
		ch, rate, name := 6, "640k", "Dolby Digital Plus 5.1"
		if m.Channels < 6 {
			ch, rate, name = min(max(m.Channels, 1), 2), "256k", "Dolby Digital Plus stereo"
		}
		s := strconv.Itoa(n)
		a = append(a, "-c:a:"+s, "eac3", "-b:a:"+s, rate, "-ac:a:"+s, strconv.Itoa(ch), "-metadata:s:a:"+s, "title="+name, "-disposition:a:"+s, "0")
		if m.Lang != "" {
			a = append(a, "-metadata:s:a:"+s, "language="+m.Lang)
		}
	}
	for i, x := range in.Subs {
		if x.Codec == "mov_text" { // MP4-only subtitles become ordinary ones
			a = append(a, fmt.Sprintf("-c:s:%d", i), "srt")
		}
	}
	// Old per-track statistics would describe the old picture.
	for _, k := range []string{"BPS", "BPS-eng", "NUMBER_OF_BYTES", "NUMBER_OF_BYTES-eng", "NUMBER_OF_FRAMES", "NUMBER_OF_FRAMES-eng"} {
		a = append(a, "-metadata:s:v:0", k+"=")
	}
	return append(a, "-metadata", Tag+"=1", "-max_muxing_queue_size", "4096", "-f", "matroska", "file:"+dst)
}

func mainAudio(in Info) Audio {
	for _, a := range in.Audio {
		if a.Default {
			return a
		}
	}
	return in.Audio[0]
}

// Convert makes the new file and returns how many frames went into it.
func (t *Tools) Convert(ctx context.Context, h *Holder, src, dst string, in Info, e Encoder, progress func(float64)) (int64, error) {
	var frames int64
	err := t.run(ctx, h, func(s float64, f int64) {
		frames = max(frames, f)
		progress(min(s/in.Duration, 0.999))
	}, EncodeArgs(src, dst, in, e)...)
	return frames, ignoreWarnings(err)
}

// Check plays the whole new file through and compares it with the original.
func (t *Tools) Check(ctx context.Context, h *Holder, dst string, size int64, old Info, frames int64, progress func(float64)) (Info, error) {
	n := t.Probe(ctx, dst, size)
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	audio := len(old.Audio)
	if NeedsDolby(old) {
		audio++
	}
	switch {
	case n.Err != "":
		return n, errors.New("the new file can't be read")
	case n.Codec != "hevc" || !n.Ours:
		return n, errors.New("the new file isn't in the right format")
	case n.Width != old.Width || n.Height != old.Height:
		return n, errors.New("the picture size changed")
	case math.Abs(n.Duration-old.Duration) > max(2, old.Duration*0.003):
		return n, fmt.Errorf("the length changed from %.0fs to %.0fs", old.Duration, n.Duration)
	case len(n.Audio) != audio:
		return n, fmt.Errorf("expected %d sound tracks but found %d", audio, len(n.Audio))
	case len(n.Subs) != len(old.Subs):
		return n, fmt.Errorf("expected %d subtitle tracks but found %d", len(old.Subs), len(n.Subs))
	case n.Attachments != old.Attachments:
		return n, errors.New("an attached font or picture went missing")
	}
	var got int64
	err := t.run(ctx, h, func(s float64, f int64) {
		got = max(got, f)
		progress(min(s/n.Duration, 0.999))
	}, "-i", "file:"+dst, "-map", "0:v:0", "-map", "0:a?", "-fps_mode", "passthrough", "-f", "null", "-")
	if err != nil {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		return n, fmt.Errorf("the new file doesn't play cleanly: %w", err)
	}
	if frames > 0 && got != frames {
		return n, fmt.Errorf("%d frames went in but %d play back", frames, got)
	}
	if want := old.Duration * old.FPS; want > 0 && math.Abs(float64(got)-want) > max(48, want*0.01) {
		return n, fmt.Errorf("about %.0f frames were expected but %d play back", want, got)
	}
	return n, nil
}
