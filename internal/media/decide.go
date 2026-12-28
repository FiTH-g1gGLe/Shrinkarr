package media

import (
	"fmt"
	"strings"
)

// What to do with a file.
const (
	Convert = "convert"
	Leave   = "leave"
	Look    = "look"
)

// Rules are the numbers behind "Best of both". Mbps describe the picture only.
type Rules struct {
	Over1080   float64 `json:"over1080"` // look at 1080p files above this
	Over720    float64 `json:"over720"`
	OverSD     float64 `json:"overSD"`
	MinSavePct float64 `json:"minSavePct"` // not worth it below this
	MinVMAF    float64 `json:"minVmaf"`    // average picture score to reach (0-100)
	MinWorst   float64 `json:"minWorst"`   // the worst 5% of frames must reach this
	MinDetail  float64 `json:"minDetail"`  // % of fine detail and grain to keep
}

func DefaultRules() Rules {
	return Rules{Over1080: 10, Over720: 6, OverSD: 3.5, MinSavePct: 25, MinVMAF: 95, MinWorst: 90, MinDetail: 60}
}

func (r Rules) Valid() bool {
	in := func(v, lo, hi float64) bool { return v >= lo && v <= hi }
	return in(r.Over1080, 1, 200) && in(r.Over720, 1, 200) && in(r.OverSD, 0.5, 200) && in(r.MinSavePct, 5, 90) &&
		in(r.MinVMAF, 80, 99) && in(r.MinWorst, 60, 99) && in(r.MinDetail, 0, 95)
}

type Verdict struct {
	Action     string `json:"action"`
	Reason     string `json:"reason"`
	EstSize    int64  `json:"estSize"`
	NeedsDolby bool   `json:"needsDolby"`
}

const DolbyRate = 6.4e5

func Res(w, h int) string {
	switch {
	case w > 2000 || h > 1200:
		return "4K"
	case w > 1300 || h > 800:
		return "1080p"
	case w > 1000 || h > 600:
		return "720p"
	}
	return "SD"
}

// NeedsDolby is true when no sound track is one any TV can play directly.
func NeedsDolby(l []Audio) bool {
	for _, a := range l {
		if tvFriendly(a) {
			return false
		}
	}
	return len(l) > 0
}

// Floor is the lowest picture bitrate we'll ever go to, whatever the score says.
func Floor(in Info) float64 {
	f := map[string]float64{"1080p": 1.5e6, "720p": 0.8e6, "SD": 0.4e6}[Res(in.Width, in.Height)]
	if in.FPS > 40 {
		f *= 1.4
	}
	return f
}

// Decide says what to do with a file. Savings from dropping sound tracks are
// kept apart, so they never make a pointless conversion look worthwhile.
func Decide(in Info, size int64, r Rules, p Plan) Verdict {
	v := decide(in, size, r, p)
	if v.Action == Convert {
		v.EstSize = max(v.EstSize-p.Drops(in.Duration), size/50)
	} else if t := TidyOnly(in, size, p); t.Action == Tidy {
		t.NeedsDolby = v.NeedsDolby
		return t
	}
	return v
}

// TidyOnly is the verdict when the picture is staying as it is.
func TidyOnly(in Info, size int64, p Plan) Verdict {
	// Copying Dolby Vision isn't proven safe, so those are left whole.
	if in.Err != "" || in.HDR == "Dolby Vision" || in.Tidied || !p.Work() {
		return Verdict{Action: Leave, EstSize: size}
	}
	return Verdict{Action: Tidy, EstSize: max(size-p.Drops(in.Duration), size/50), Reason: p.Text() + ". The picture stays as it is"}
}

func decide(in Info, size int64, r Rules, p Plan) Verdict {
	v := Verdict{Action: Leave, EstSize: size}
	if in.Err != "" {
		v.Action, v.Reason = Look, in.Err
		return v
	}
	v.NeedsDolby = NeedsDolby(p.Audio)
	res := Res(in.Width, in.Height)
	switch {
	case in.Ours:
		v.Reason = "Already converted by Shrinkarr"
		return v
	case in.HDR != "":
		v.Reason = in.HDR + " picture: converting could spoil it"
		return v
	case res == "4K":
		v.Reason = "4K is left alone for now"
		return v
	case in.Codec == "hevc" || in.Codec == "av1" || in.Codec == "vp9" || in.Codec == "vvc":
		v.Reason = "Already in an efficient format"
		return v
	}
	limit, ceiling := r.Over1080, 8.0
	switch res {
	case "720p":
		limit, ceiling = r.Over720, 4
	case "SD":
		limit, ceiling = r.OverSD, 2
	}
	mbps := in.VideoRate / 1e6
	if in.FPS > 40 { // 50/60fps genuinely needs more data
		limit, ceiling = limit*1.4, ceiling*1.4
	}
	if mbps <= limit {
		v.Reason = fmt.Sprintf("Already a sensible size for %s (%.1f Mbps)", res, mbps)
		return v
	}
	if in.Interlaced {
		v.Action, v.Reason = Look, "Interlaced TV-style picture: needs special handling, so it's left alone"
		return v
	}
	newRate := min(mbps*0.5, ceiling) * 1e6
	est := float64(size) - (in.VideoRate-newRate)*in.Duration/8
	if v.NeedsDolby {
		est += DolbyRate * in.Duration / 8
	}
	est = max(est, newRate*in.Duration/8)
	save := (1 - est/float64(size)) * 100 // the picture alone has to be worth it
	if save < r.MinSavePct {
		v.Reason = fmt.Sprintf("Would only save about %.0f%%", max(save, 0))
		return v
	}
	v.Action, v.EstSize = Convert, int64(est)
	v.Reason = fmt.Sprintf("Large %s file in %s (%.1f Mbps)", res, CodecName(in.Codec), mbps)
	return v
}

func CodecName(c string) string {
	if n := map[string]string{"h264": "H.264", "hevc": "HEVC", "mpeg2video": "MPEG-2", "mpeg4": "MPEG-4", "vc1": "VC-1", "": ""}[c]; n != "" || c == "" {
		return n
	}
	return strings.ToUpper(c)
}

func AudioName(t Audio) string {
	n := map[string]string{"truehd": "TrueHD", "eac3": "Dolby Digital Plus", "ac3": "Dolby Digital", "dts": "DTS", "aac": "AAC", "flac": "FLAC", "mp3": "MP3", "opus": "Opus"}[t.Codec]
	if n == "" {
		n = strings.ToUpper(t.Codec)
	}
	if t.Codec == "dts" && strings.Contains(t.Profile, "MA") {
		n = "DTS-HD MA"
	}
	if strings.Contains(t.Profile, "Atmos") {
		n += " Atmos"
	}
	return strings.TrimSpace(n + " " + map[int]string{1: "mono", 2: "stereo", 6: "5.1", 7: "6.1", 8: "7.1"}[t.Channels])
}
