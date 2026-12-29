package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// EncodeArgs builds the real conversion: new picture, the planned tracks copied.
func EncodeArgs(src, dst string, in Info, p Plan, on bool, e Encoder) []string {
	a := []string{"-fflags", "+genpts", "-i", "file:" + src}
	dolby := NeedsDolby(p.Audio)
	a = append(a, p.trackArgs(in, dolby)...)
	a = append(a, e.args()...)
	a = append(a, "-fps_mode", "passthrough")
	a = append(a, p.flagArgs(on)...)
	if dolby {
		m, n := mainAudio(p.Audio), len(p.Audio)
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
	// Old per-track statistics would describe the old picture.
	for _, k := range []string{"BPS", "BPS-eng", "NUMBER_OF_BYTES", "NUMBER_OF_BYTES-eng", "NUMBER_OF_FRAMES", "NUMBER_OF_FRAMES-eng"} {
		a = append(a, "-metadata:s:v:0", k+"=")
	}
	return append(a, "-metadata", Tag+"=1", "-max_muxing_queue_size", "4096", "-f", "matroska", "file:"+dst)
}

func mainAudio(l []Audio) Audio {
	for _, a := range l {
		if a.Default {
			return a
		}
	}
	return l[0]
}

// TidyArgs copies the picture and the planned tracks, bit for bit.
func TidyArgs(src, dst string, in Info, p Plan) []string {
	a := append([]string{"-fflags", "+genpts", "-i", "file:" + src}, p.trackArgs(in, false)...)
	a = append(a, p.flagArgs(true)...)
	return append(a, "-metadata", TidyTag+"=1", "-max_muxing_queue_size", "4096", "-f", "matroska", "file:"+dst)
}

// TidyFile makes a copy of the file without the tracks nobody wants.
func (t *Tools) TidyFile(ctx context.Context, h *Holder, src, dst string, in Info, p Plan, progress func(float64)) error {
	return ignoreWarnings(t.run(ctx, h, func(s float64, _ int64) { progress(min(s/in.Duration, 0.999)) }, TidyArgs(src, dst, in, p)...))
}

// hashes fingerprints tracks exactly as they're stored.
func (t *Tools) hashes(ctx context.Context, h *Holder, src string, tracks []int) ([]string, error) {
	args := []string{"-hide_banner", "-nostdin", "-v", "error", "-i", "file:" + src}
	for _, i := range tracks {
		args = append(args, "-map", fmt.Sprintf("0:%d", i))
	}
	c := t.command(ctx, t.FFmpeg, append(args, "-c", "copy", "-f", "streamhash", "-hash", "md5", "-")...)
	var out bytes.Buffer
	c.Stdout = &out
	if err := startWait(c, h); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("couldn't compare the new file with the original")
	}
	var l []string
	for _, x := range strings.Fields(out.String()) {
		_, sum, _ := strings.Cut(x, "MD5=")
		l = append(l, sum)
	}
	if len(l) != len(tracks) {
		return nil, errors.New("couldn't compare the new file with the original")
	}
	return l, nil
}

// SameTracks checks the copied tracks are identical in both files. Some old
// containers store the same track differently, so "no" isn't proof of damage.
func (t *Tools) SameTracks(ctx context.Context, h *Holder, src, dst string, old, now Info, p Plan, progress func(float64)) (bool, error) {
	a, b := []int{old.VideoIndex}, []int{now.VideoIndex}
	for i, x := range p.Audio {
		a, b = append(a, x.Index), append(b, now.Audio[i].Index)
	}
	x, err := t.hashes(ctx, h, src, a)
	if err != nil {
		return false, err
	}
	progress(0.5)
	y, err := t.hashes(ctx, h, dst, b)
	if err != nil {
		return false, err
	}
	progress(0.99)
	return slices.Equal(x, y), nil
}

// Convert makes the new file and returns how many frames went into it.
func (t *Tools) Convert(ctx context.Context, h *Holder, src, dst string, in Info, p Plan, on bool, e Encoder, progress func(float64)) (int64, error) {
	var frames int64
	err := t.run(ctx, h, func(s float64, f int64) {
		frames = max(frames, f)
		progress(min(s/in.Duration, 0.999))
	}, EncodeArgs(src, dst, in, p, on, e)...)
	return frames, ignoreWarnings(err)
}

// match compares the new file's make-up with what was planned.
func (t *Tools) match(ctx context.Context, src, dst string, n, old Info, p Plan, audio int, codec string) error {
	switch {
	case n.Err != "":
		return errors.New("the new file can't be read")
	case n.Codec != codec:
		return errors.New("the new file isn't in the right format")
	case n.Width != old.Width || n.Height != old.Height:
		return errors.New("the picture size changed")
	case math.Abs(n.Duration-old.Duration) > max(2, old.Duration*0.003):
		return fmt.Errorf("the length changed from %.0fs to %.0fs", old.Duration, n.Duration)
	case len(n.Audio) != audio:
		return fmt.Errorf("expected %d sound tracks but found %d", audio, len(n.Audio))
	case len(n.Subs) != len(p.Subs):
		return fmt.Errorf("expected %d subtitle tracks but found %d", len(p.Subs), len(n.Subs))
	case n.Attachments != old.Attachments:
		return errors.New("an attached font or picture went missing")
	}
	for i, x := range p.Audio {
		y := n.Audio[i]
		if y.Codec != x.Codec || y.Channels != x.Channels || !unlabelled(x.Lang) && y.Lang != x.Lang {
			return errors.New("the wrong sound track was kept")
		}
		if d := (y.Start - n.Start) - (x.Start - old.Start); math.Abs(d) > 0.15 && !t.inSync(ctx, src, dst, old, n, x, y, codec == old.Codec) {
			return fmt.Errorf("the sound moved by %.2fs against the picture", d)
		}
	}
	return nil
}

// CheckTidy proves a tidied file holds exactly the same picture and sound. If
// the container stores them differently, it plays the whole file instead.
func (t *Tools) CheckTidy(ctx context.Context, h *Holder, src, dst string, size int64, old Info, p Plan, progress func(float64)) (Info, error) {
	n := t.Probe(ctx, dst, size)
	if n.Err == "" {
		n.Duration = t.Length(ctx, dst, n)
	}
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	if err := t.match(ctx, src, dst, n, old, p, len(p.Audio), old.Codec); err != nil {
		return n, err
	}
	if !n.Tidied {
		return n, errors.New("the new file isn't in the right format")
	}
	same, err := t.SameTracks(ctx, h, src, dst, old, n, p, progress)
	if err != nil || same {
		return n, err
	}
	return n, t.play(ctx, h, dst, n, old, 0, progress)
}

// Check plays the whole new file through and compares it with the original.
func (t *Tools) Check(ctx context.Context, h *Holder, src, dst string, size int64, old Info, p Plan, frames int64, progress func(float64)) (Info, error) {
	n := t.Probe(ctx, dst, size)
	if n.Err == "" {
		n.Duration = t.Length(ctx, dst, n)
	}
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	audio := len(p.Audio)
	if NeedsDolby(p.Audio) {
		audio++
	}
	if err := t.match(ctx, src, dst, n, old, p, audio, "hevc"); err != nil {
		return n, err
	}
	if !n.Ours {
		return n, errors.New("the new file isn't in the right format")
	}
	return n, t.play(ctx, h, dst, n, old, frames, progress)
}

func (t *Tools) play(ctx context.Context, h *Holder, dst string, n, old Info, frames int64, progress func(float64)) error {
	var got int64
	err := t.run(ctx, h, func(s float64, f int64) {
		got = max(got, f)
		progress(min(s/n.Duration, 0.999))
	}, "-i", "file:"+dst, "-map", "0:v:0", "-map", "0:a?", "-fps_mode", "passthrough", "-f", "null", "-")
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("the new file doesn't play cleanly: %w", err)
	}
	if frames > 0 && got != frames {
		return fmt.Errorf("%d frames went in but %d play back", frames, got)
	}
	if want := old.Duration * old.FPS; want > 0 && math.Abs(float64(got)-want) > max(48, want*0.01) {
		return fmt.Errorf("about %.0f frames were expected but %d play back", want, got)
	}
	return nil
}
