package engine

import (
	"fmt"

	"signalmedia.live/encoroute/internal/media/core"
)

// Plan is the compatibility planner's decision for one output (ARCHITECTURE §3.0).
//
// The planner never inserts a video encode. It walks the ladder: passthrough → repackage →
// protocol upgrade (Enhanced RTMP, HEVC in fMP4) → track selection → audio-only conversion →
// fall back to another delivery method → mark incompatible with a fix to apply at the source.
// Video is encoded only for a transcode profile the user attaches to the route.
type Plan struct {
	Sel          []int    `json:"tracks"`                  // core track indexes carried
	Mode         string   `json:"mode"`                    // copy | audio (audio converted, video copied) | transcode (route profile)
	AudioConvert string   `json:"audio_convert,omitempty"` // audio codec the output needs converted to (cheap; video copied)
	Processors   []string `json:"processors,omitempty"`    // shared ffmpeg processes this output reads through
	Notes        []string `json:"notes,omitempty"`         // what the planner did, for the UI
	Incompatible string   `json:"incompatible,omitempty"`  // why the output cannot run
	Suggest      string   `json:"suggest,omitempty"`       // how to fix it without transcoding
}

// OK reports whether the output can run.
func (p Plan) OK() bool { return p.Incompatible == "" }

type caps struct {
	video, audio  map[core.Codec]bool
	maxVideo      int  // max video tracks (0 = unlimited)
	maxAudio      int  // max audio tracks
	noReorder     bool // B-frames not allowed
	upgradeNote   map[core.Codec]string
	fallback      string
	audioRequired bool
	convertTo     core.Codec // audio codec to convert unsupported audio to
}

func capsFor(protocol string) caps {
	all := map[core.Codec]bool{core.H264: true, core.H265: true}
	allAudio := map[core.Codec]bool{core.AAC: true, core.Opus: true}
	switch protocol {
	case "rtmp", "rtmps":
		return caps{video: all, audio: map[core.Codec]bool{core.AAC: true}, maxVideo: 1, maxAudio: 1, convertTo: core.AAC,
			upgradeNote: map[core.Codec]string{
				core.H265: "HEVC is sent with Enhanced RTMP; the destination must support it (YouTube and Twitch do)",
			}}
	case "srt", "rtsp", "rtsps":
		return caps{video: all, audio: allAudio}
	case "hls", "llhls":
		return caps{video: all, audio: allAudio, maxVideo: 1, maxAudio: 1, upgradeNote: map[core.Codec]string{
			core.H265: "HEVC is packaged in fMP4 HLS (Safari, most smart TVs; not every browser)",
		}}
	case "whep":
		return caps{video: map[core.Codec]bool{core.H264: true}, audio: map[core.Codec]bool{core.Opus: true},
			maxVideo: 1, maxAudio: 1, noReorder: true, fallback: "llhls", convertTo: core.Opus}
	}
	return caps{}
}

// PlanFor decides which tracks an output on protocol can carry without encoding. order lists
// the candidate tracks in output order (nil: every track, in order).
func PlanFor(protocol string, tracks []*core.Track, reordered bool, order []int) Plan {
	c := capsFor(protocol)
	p := Plan{Mode: "copy"}
	nv, na := 0, 0
	var droppedAudio, droppedVideo []string
	if order == nil {
		for i := range tracks {
			order = append(order, i)
		}
	}
	for _, i := range order {
		if i < 0 || i >= len(tracks) {
			continue
		}
		t := tracks[i]
		switch t.Kind {
		case core.Video:
			if !c.video[t.Codec] {
				droppedVideo = append(droppedVideo, string(t.Codec))
				continue
			}
			if c.maxVideo > 0 && nv >= c.maxVideo {
				p.Notes = append(p.Notes, fmt.Sprintf("extra video track %d not carried (%s carries one)", i, protocol))
				continue
			}
			nv++
		case core.Audio:
			if c.maxAudio > 0 && na >= c.maxAudio {
				p.Notes = append(p.Notes, fmt.Sprintf("extra audio track %d not carried (%s carries one; use the route's audio map to choose)", i, protocol))
				continue
			}
			if !c.audio[t.Codec] {
				if c.convertTo != "" {
					p.AudioConvert = string(c.convertTo) // ladder step 5: convert audio only
				} else {
					droppedAudio = append(droppedAudio, string(t.Codec))
					continue
				}
			}
			na++
		}
		if n, ok := c.upgradeNote[t.Codec]; ok {
			p.Notes = append(p.Notes, n)
		}
		p.Sel = append(p.Sel, i)
	}
	hasVideo := false
	for _, i := range order {
		if i >= 0 && i < len(tracks) {
			hasVideo = hasVideo || tracks[i].Kind == core.Video
		}
	}
	switch {
	case hasVideo && nv == 0:
		p.Incompatible = fmt.Sprintf("%s cannot carry %v video without transcoding", protocol, droppedVideo)
		p.Suggest = suggestion(protocol, c, droppedVideo)
	case nv > 0 && c.noReorder && reordered:
		p.Incompatible = "the source uses B-frames, which WebRTC cannot play without transcoding"
		p.Suggest = "Use the LL-HLS output for this route, or set the encoder to bframes=0 (x264 tune=zerolatency, NVENC bf=0)"
	case len(p.Sel) == 0:
		p.Incompatible = fmt.Sprintf("%s cannot carry any track of this input", protocol)
		p.Suggest = suggestion(protocol, c, append(droppedVideo, droppedAudio...))
	}
	if p.OK() && len(droppedAudio) > 0 {
		p.Notes = append(p.Notes, fmt.Sprintf("%v audio is not carried over %s", droppedAudio, protocol))
	}
	if !p.OK() {
		p.Sel, p.AudioConvert = nil, ""
	}
	return p
}

func suggestion(protocol string, c caps, codecs []string) string {
	if c.fallback != "" {
		return fmt.Sprintf("Play this route over %s instead, or send %v from the source", c.fallback, keys(c.video))
	}
	return fmt.Sprintf("Send %v from the source, or attach a transcode profile to this route (this encodes video)", keys(c.video))
}

func keys(m map[core.Codec]bool) []string {
	var out []string
	for _, k := range []core.Codec{core.H264, core.H265, core.AAC, core.Opus} {
		if m[k] {
			out = append(out, string(k))
		}
	}
	return out
}
