package media

import (
	"fmt"
	"regexp"
	"strings"
)

// TidyTag marks a file whose tracks were tidied without touching the picture.
const TidyTag = "SHRINKARR_TIDY"

// Tidy is for files that don't need converting but carry tracks nobody wants.
const Tidy = "tidy"

// Plan says which sound and subtitle tracks go into the new file.
type Plan struct {
	Audio     []Audio `json:"audio"`
	Subs      []Sub   `json:"subs"`
	English   bool    `json:"english"`   // an English soundtrack was found
	NoEnglish bool    `json:"noEnglish"` // every soundtrack is labelled as something else
	Unsure    bool    `json:"unsure"`    // unlabelled sound, and nothing says it's English
	SubsOn    int     `json:"subsOn"`    // position of the subtitles to switch on, or -1
	fix       bool    // the right subtitles are there but not switched on
	dropA     []Audio
	dropS     int
}

var (
	extraRe  = regexp.MustCompile(`(?i)commentar|audio descri|descriptive|described|visually impaired|\bAD\b`)
	forcedRe = regexp.MustCompile(`(?i)forced|foreign parts|signs`)
	sdhRe    = regexp.MustCompile(`(?i)\bSDH\b|hearing impaired|\bCC\b`)
)

func unlabelled(l string) bool {
	switch strings.ToLower(l) {
	case "", "und", "unk", "mis", "mul", "zxx":
		return true
	}
	return false
}

func english(lang, title string) bool {
	l := strings.ToLower(lang)
	return l == "eng" || l == "en" || strings.HasPrefix(l, "en-") || unlabelled(l) && strings.Contains(strings.ToLower(title), "english")
}

func (a Audio) extra() bool { return a.Extra || extraRe.MatchString(a.Title) }
func (s Sub) forced() bool  { return s.Forced || forcedRe.MatchString(s.Title) }
func (s Sub) English() bool { return english(s.Lang, s.Title) }

// tvFriendly is sound that any TV or stick can play without help.
func tvFriendly(a Audio) bool {
	switch a.Codec {
	case "ac3", "eac3", "aac", "mp3":
		return true
	}
	return false
}

// better ranks soundtracks: more speakers first, then lossless, then data.
func better(a, b Audio) bool {
	if a.Channels != b.Channels {
		return a.Channels > b.Channels
	}
	ll := func(x Audio) bool {
		return x.Codec == "truehd" || x.Codec == "flac" || strings.HasPrefix(x.Codec, "pcm") || x.Codec == "dts" && strings.Contains(x.Profile, "MA")
	}
	if ll(a) != ll(b) {
		return ll(a)
	}
	return a.Rate > b.Rate
}

func bestAudio(l []Audio) (b Audio, ok bool) {
	for _, a := range l {
		if !ok || better(a, b) {
			b, ok = a, true
		}
	}
	return
}

// PlanTracks picks the tracks to keep. With on false, everything stays.
//
// The rules: the best English soundtrack, plus an ordinary Dolby or AAC one if
// the best is a kind TVs can't play; English subtitles; and nothing else. With
// no English sound, all the sound stays. Unlabelled tracks are never guessed at.
func PlanTracks(in Info, on bool) Plan {
	p := Plan{Audio: in.Audio, Subs: in.Subs, SubsOn: -1}
	var eng, unknown []Audio
	for _, a := range in.Audio {
		switch {
		case a.extra():
		case english(a.Lang, a.Title):
			eng = append(eng, a)
		case unlabelled(a.Lang):
			unknown = append(unknown, a)
		}
	}
	best, ok := bestAudio(eng)
	p.English = ok
	p.Unsure = !ok && len(unknown) > 0
	p.NoEnglish = !ok && len(unknown) == 0 && len(in.Audio) > 0
	if !on || in.Err != "" {
		return p
	}
	if ok {
		keep := map[int]bool{best.Index: true}
		if !tvFriendly(best) {
			var plain []Audio
			for _, a := range eng {
				if tvFriendly(a) {
					plain = append(plain, a)
				}
			}
			if a, ok := bestAudio(plain); ok {
				keep[a.Index] = true
			}
		}
		for _, a := range unknown {
			keep[a.Index] = true
		}
		p.Audio = []Audio{best}
		for _, a := range in.Audio {
			if a.Index == best.Index {
				continue
			}
			if keep[a.Index] {
				p.Audio = append(p.Audio, a)
			} else {
				p.dropA = append(p.dropA, a)
			}
		}
	}
	var subs []Sub
	haveEng := false
	for _, s := range in.Subs {
		if s.English() && !extraRe.MatchString(s.Title) {
			haveEng = true
			subs = append(subs, s)
		} else if unlabelled(s.Lang) && !s.English() {
			subs = append(subs, s)
		}
	}
	// Foreign sound and no English subtitles: whatever's there is all there is.
	if p.English || haveEng {
		p.dropS = len(in.Subs) - len(subs)
		p.Subs = subs
	}
	if p.English || p.NoEnglish {
		p.SubsOn = p.startOn()
		p.fix = p.NoEnglish && p.SubsOn >= 0 && !p.Subs[p.SubsOn].Default
	}
	return p
}

// startOn picks the subtitles to switch on: with English sound, only the ones
// for foreign lines; without it, the full English ones.
func (p Plan) startOn() int {
	best, top := -1, -1
	for i, s := range p.Subs {
		if !s.English() || s.forced() != p.English {
			continue
		}
		n := 0
		if !s.SDH && !sdhRe.MatchString(s.Title) {
			n += 2
		}
		if s.Codec == "subrip" || s.Codec == "mov_text" || s.Codec == "ass" {
			n++
		}
		if n > top {
			best, top = i, n
		}
	}
	return best
}

// Work reports whether the plan changes anything.
func (p Plan) Work() bool { return len(p.dropA) > 0 || p.dropS > 0 || p.fix }

// Drops is roughly how many bytes the unwanted sound takes up.
func (p Plan) Drops(dur float64) int64 {
	var n float64
	for _, a := range p.dropA {
		n += a.Rate * dur / 8
	}
	return int64(n)
}

func some(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// Text describes the plan, such as "Removes 3 extra sound tracks and 12 subtitles".
func (p Plan) Text() string {
	var l []string
	if n := len(p.dropA); n > 0 {
		l = append(l, some(n, "extra sound track"))
	}
	if p.dropS > 0 {
		l = append(l, some(p.dropS, "extra subtitle"))
	}
	switch {
	case len(l) > 0:
		return "Removes " + strings.Join(l, " and ")
	case p.fix:
		return "Switches English subtitles on"
	}
	return ""
}

// LosesOriginal reports whether the film's own language goes, given what
// Radarr or Sonarr says it is ("" when nobody knows).
func (p Plan) LosesOriginal(orig string) bool {
	if orig != "" && !strings.EqualFold(orig, "unknown") {
		if strings.EqualFold(orig, "english") {
			return false
		}
		return p.English && len(p.dropA) > 0
	}
	for _, a := range p.dropA {
		if a.Default && !a.extra() && !english(a.Lang, a.Title) {
			return true
		}
	}
	return false
}

// HasEnglishSubs reports whether proper English subtitles are in the file.
func HasEnglishSubs(in Info) bool {
	for _, s := range in.Subs {
		if s.English() && !s.forced() && !extraRe.MatchString(s.Title) {
			return true
		}
	}
	return false
}

// UnlabelledSubs reports whether there are subtitles nobody can vouch for.
func UnlabelledSubs(in Info) bool {
	for _, s := range in.Subs {
		if unlabelled(s.Lang) && !s.English() && !s.forced() {
			return true
		}
	}
	return false
}

// trackArgs maps the planned tracks and sets which ones start switched on.
func (p Plan) trackArgs(in Info, dolby bool) []string {
	a := []string{"-map", fmt.Sprintf("0:%d", in.VideoIndex)}
	for _, x := range p.Audio {
		a = append(a, "-map", fmt.Sprintf("0:%d", x.Index))
	}
	if dolby {
		a = append(a, "-map", fmt.Sprintf("0:%d", mainAudio(p.Audio).Index))
	}
	for _, x := range p.Subs {
		a = append(a, "-map", fmt.Sprintf("0:%d", x.Index))
	}
	return append(a, "-map", "0:t?", "-map_metadata", "0", "-map_chapters", "0", "-c", "copy")
}

func (p Plan) flagArgs(on bool) []string {
	var a []string
	if on && p.English {
		for i := range p.Audio {
			v := "-default"
			if i == 0 {
				v = "+default"
			}
			a = append(a, fmt.Sprintf("-disposition:a:%d", i), v)
		}
	}
	for i, x := range p.Subs {
		if on && (p.English || p.SubsOn >= 0) {
			v := "-default"
			if i == p.SubsOn {
				v = "+default"
			}
			a = append(a, fmt.Sprintf("-disposition:s:%d", i), v)
		}
		if x.Codec == "mov_text" { // MP4-only subtitles become ordinary ones
			a = append(a, fmt.Sprintf("-c:s:%d", i), "srt")
		}
	}
	return a
}
