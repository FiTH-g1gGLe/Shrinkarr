// Package media reads, tests, converts and checks video files with FFmpeg.
package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Tag is written into every file Shrinkarr makes, so it never converts one twice.
const Tag = "SHRINKARR"

// InfoVersion goes up when we learn more about files, so they're read again.
const InfoVersion = 2

// Info is what we learn about one file. Rates are bits per second.
type Info struct {
	V           int     `json:"v,omitempty"` // see InfoVersion
	Codec       string  `json:"codec,omitempty"`
	VideoIndex  int     `json:"videoIndex,omitempty"`
	Width       int     `json:"width,omitempty"`
	Height      int     `json:"height,omitempty"`
	FPS         float64 `json:"fps,omitempty"`
	Depth       int     `json:"depth,omitempty"`
	HDR         string  `json:"hdr,omitempty"`
	Interlaced  bool    `json:"interlaced,omitempty"`
	Duration    float64 `json:"duration,omitempty"`
	VideoRate   float64 `json:"videoRate,omitempty"`
	Audio       []Audio `json:"audio,omitempty"`
	Subs        []Sub   `json:"subs,omitempty"`
	Attachments int     `json:"attachments,omitempty"`
	Ours        bool    `json:"ours,omitempty"`
	Tidied      bool    `json:"tidied,omitempty"`
	Start       float64 `json:"start,omitempty"` // when the picture starts, in seconds
	Err         string  `json:"err,omitempty"`
}

type Audio struct {
	Index    int     `json:"index"`
	Codec    string  `json:"codec"`
	Profile  string  `json:"profile,omitempty"`
	Channels int     `json:"channels"`
	Lang     string  `json:"lang,omitempty"`
	Title    string  `json:"title,omitempty"`
	Default  bool    `json:"default,omitempty"`
	Rate     float64 `json:"rate"`
	Extra    bool    `json:"extra,omitempty"` // commentary or audio description
	Start    float64 `json:"start,omitempty"`
}

type Sub struct {
	Index   int    `json:"index"`
	Codec   string `json:"codec"`
	Lang    string `json:"lang,omitempty"`
	Title   string `json:"title,omitempty"`
	Default bool   `json:"default,omitempty"`
	Forced  bool   `json:"forced,omitempty"`
	SDH     bool   `json:"sdh,omitempty"`
}

type ffStream struct {
	Index       int               `json:"index"`
	Type        string            `json:"codec_type"`
	Codec       string            `json:"codec_name"`
	Tag         string            `json:"codec_tag_string"`
	Profile     string            `json:"profile"`
	PixFmt      string            `json:"pix_fmt"`
	Width       int               `json:"width"`
	Height      int               `json:"height"`
	FPS         string            `json:"avg_frame_rate"`
	Field       string            `json:"field_order"`
	Transfer    string            `json:"color_transfer"`
	StartTime   string            `json:"start_time"`
	BitRate     string            `json:"bit_rate"`
	Channels    int               `json:"channels"`
	Tags        map[string]string `json:"tags"`
	Disposition map[string]int    `json:"disposition"`
	SideData    []struct {
		Type string `json:"side_data_type"`
	} `json:"side_data_list"`
}

// Probe only ever reads the file.
func (t *Tools) Probe(ctx context.Context, path string, size int64) Info {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	out, err := t.command(ctx, t.FFprobe, "-v", "error", "-of", "json", "-show_streams", "-show_format", "-i", "file:"+path).Output()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Info{Err: "Took too long to read"}
		}
		return Info{Err: "Can't be read: it may be damaged or incomplete"}
	}
	return parseProbe(out, size)
}

func parseProbe(raw []byte, size int64) Info {
	var o struct {
		Streams []ffStream `json:"streams"`
		Format  struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return Info{Err: "FFprobe gave an unexpected answer"}
	}
	in := Info{V: InfoVersion, Duration: num(o.Format.Duration), VideoIndex: -1}
	for k := range o.Format.Tags {
		in.Ours = in.Ours || strings.EqualFold(k, Tag)
		in.Tidied = in.Tidied || strings.EqualFold(k, TidyTag)
	}
	var v *ffStream
	var audioTotal float64
	for i := range o.Streams {
		s := &o.Streams[i]
		switch s.Type {
		case "video":
			if v == nil && s.Disposition["attached_pic"] == 0 && s.Codec != "png" && s.Codec != "mjpeg" {
				v = s
			}
		case "audio":
			a := Audio{Index: s.Index, Codec: s.Codec, Profile: s.Profile, Channels: s.Channels, Lang: s.Tags["language"],
				Title: s.Tags["title"], Default: s.Disposition["default"] == 1, Rate: streamRate(s),
				Extra: s.Disposition["comment"] == 1 || s.Disposition["visual_impaired"] == 1 || s.Disposition["descriptions"] == 1, Start: num(s.StartTime)}
			if a.Rate == 0 {
				a.Rate = guessAudioRate(a)
			}
			audioTotal += a.Rate
			in.Audio = append(in.Audio, a)
		case "subtitle":
			in.Subs = append(in.Subs, Sub{Index: s.Index, Codec: s.Codec, Lang: s.Tags["language"], Title: s.Tags["title"],
				Default: s.Disposition["default"] == 1, Forced: s.Disposition["forced"] == 1, SDH: s.Disposition["hearing_impaired"] == 1})
		case "attachment":
			in.Attachments++
		}
	}
	if v == nil {
		in.Err = "There's no video in this file"
		return in
	}
	in.VideoIndex, in.Codec, in.Width, in.Height, in.FPS, in.Depth = v.Index, v.Codec, v.Width, v.Height, frac(v.FPS), 8
	in.Start = num(v.StartTime)
	if strings.Contains(v.PixFmt, "10") {
		in.Depth = 10
	} else if strings.Contains(v.PixFmt, "12") {
		in.Depth = 12
	}
	switch v.Field {
	case "tt", "bb", "tb", "bt":
		in.Interlaced = true
	}
	switch v.Transfer {
	case "smpte2084":
		in.HDR = "HDR10"
	case "arib-std-b67":
		in.HDR = "HLG"
	}
	if strings.HasPrefix(v.Tag, "dvh") || strings.HasPrefix(v.Tag, "dva") {
		in.HDR = "Dolby Vision"
	}
	for _, d := range v.SideData {
		if strings.Contains(d.Type, "DOVI") {
			in.HDR = "Dolby Vision"
		}
	}
	if in.Duration <= 0 {
		in.Err = "Its length is unknown: it may be damaged or incomplete"
		return in
	}
	whole := float64(size) * 8 / in.Duration
	in.VideoRate = streamRate(v)
	// Fall back to "whole file minus sound" when the figure is missing or impossible.
	if in.VideoRate <= 0 || in.VideoRate > whole {
		in.VideoRate = max(whole-audioTotal, whole*0.5)
	}
	return in
}

func streamRate(s *ffStream) float64 {
	if r := num(s.BitRate); r > 0 {
		return r
	}
	for k, v := range s.Tags {
		if k == "BPS" || strings.HasPrefix(k, "BPS-") {
			return num(v)
		}
	}
	return 0
}

func guessAudioRate(a Audio) float64 {
	switch {
	case a.Codec == "truehd":
		return 4e6
	case a.Codec == "dts" && strings.Contains(a.Profile, "MA"):
		return 3.5e6
	case a.Codec == "dts":
		return 1.5e6
	case a.Codec == "flac" || strings.HasPrefix(a.Codec, "pcm"):
		return float64(max(a.Channels, 2)) * 5e5
	case a.Codec == "ac3" || a.Codec == "eac3":
		return 6.4e5
	}
	return 2e5
}

func num(s string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f < 0 || f != f || f > 1e15 {
		return 0
	}
	return f
}

func frac(s string) float64 {
	var a, b float64
	if n, _ := fmt.Sscanf(s, "%f/%f", &a, &b); n == 2 && b > 0 {
		return a / b
	}
	return 0
}
