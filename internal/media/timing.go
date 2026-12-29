package media

import (
	"context"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

type packet struct {
	at   float64
	hash string
}

// packets lists one track's packets from a moment on.
func (t *Tools) packets(ctx context.Context, path string, stream int, from, sec float64, hash bool) []packet {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	span := fsec(max(from, 0)) + "%"
	if sec > 0 {
		span += "+" + fsec(sec)
	}
	args := []string{"-v", "error", "-select_streams", strconv.Itoa(stream), "-read_intervals", span, "-of", "csv=p=0"}
	if hash {
		args = append(args, "-show_data_hash", "md5", "-show_entries", "packet=pts_time,data_hash")
	} else {
		args = append(args, "-show_entries", "packet=pts_time")
	}
	raw, err := t.command(ctx, t.FFprobe, append(args, "-i", "file:"+path)...).Output()
	if err != nil {
		return nil
	}
	var out []packet
	for _, l := range strings.Fields(string(raw)) {
		p := strings.Split(strings.Trim(l, ","), ",")
		at, err := strconv.ParseFloat(p[0], 64)
		if err != nil {
			continue
		}
		x := packet{at: at}
		if len(p) > 1 {
			x.hash = p[1]
		}
		out = append(out, x)
	}
	return out
}

// Length is how long the picture runs. A file can claim to be longer, when one
// of its other tracks (often a subtitle that's about to go) runs on past the end.
func (t *Tools) Length(ctx context.Context, path string, in Info) float64 {
	var end float64
	for _, p := range t.packets(ctx, path, in.VideoIndex, in.Duration, 0, false) {
		end = max(end, p.at)
	}
	end -= in.Start
	if end > in.Duration*0.3 && end < in.Duration-2 {
		return end
	}
	return in.Duration
}

// shift is how much later a copied track runs in b than in a, found by matching
// the very same packets in the middle of both files.
func (t *Tools) shift(ctx context.Context, a, b string, sa, sb int, at float64) (float64, bool) {
	seen := map[string]float64{}
	twice := map[string]bool{}
	for _, p := range t.packets(ctx, a, sa, at, 6, true) {
		if _, dup := seen[p.hash]; dup || p.hash == "" {
			twice[p.hash] = true // silence repeats, so it proves nothing
		}
		seen[p.hash] = p.at
	}
	var d []float64
	for _, p := range t.packets(ctx, b, sb, max(at-6, 0), 18, true) {
		if x, ok := seen[p.hash]; ok && !twice[p.hash] {
			d = append(d, p.at-x)
		}
	}
	if len(d) < 5 {
		return 0, false
	}
	sort.Float64s(d)
	return d[len(d)/2], true
}

// inSync is the second opinion when the tracks' start times don't agree. Those
// are only an estimate, so this looks at where the sound really is, in two places.
func (t *Tools) inSync(ctx context.Context, src, dst string, old, n Info, x, y Audio, tidy bool) bool {
	good := 0
	for _, f := range []float64{0.25, 0.6} {
		at := old.Duration * f
		s, ok := t.shift(ctx, src, dst, x.Index, y.Index, at)
		if !ok {
			continue
		}
		v := n.Start - old.Start
		if tidy { // the picture is a copy too, so it can be matched the same way
			if v, ok = t.shift(ctx, src, dst, old.VideoIndex, n.VideoIndex, at); !ok {
				continue
			}
		}
		if math.Abs(s-v) > 0.15 {
			return false
		}
		good++
	}
	return good > 0
}
