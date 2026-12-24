// Package core is Encoroute's internal stream model. Every protocol is reduced to timestamped
// access units on tracks; muxers re-wrap the same immutable bytes for each output, so routing
// costs no decoding and no copying of payloads.
package core

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
)

// Kind is video or audio.
type Kind string

const (
	Video Kind = "video"
	Audio Kind = "audio"
)

// Codec identifiers.
type Codec string

const (
	H264 Codec = "h264"
	H265 Codec = "h265"
	AAC  Codec = "aac"
	Opus Codec = "opus"
)

// Track describes one elementary stream. A Track is immutable once published: a parameter
// change (e.g. a new SPS after a resolution change) produces a new Track value.
type Track struct {
	Kind      Kind
	Codec     Codec
	ClockRate int // 90000 for video, sample rate for audio

	// Video parameter sets (Annex-B NALUs without start codes).
	VPS, SPS, PPS []byte

	// Audio.
	AACConfig    *mpeg4audio.AudioSpecificConfig
	SampleRate   int
	ChannelCount int
}

// Compatible reports whether two tracks can follow each other on one output without
// re-initialising muxers (same kind and codec; parameters may differ and are re-signalled in-band).
func (t *Track) Compatible(o *Track) bool {
	return t.Kind == o.Kind && t.Codec == o.Codec && (t.Kind == Video || t.ClockRate == o.ClockRate)
}

// SameParams reports whether the parameter sets are byte-identical.
func (t *Track) SameParams(o *Track) bool {
	return bytes.Equal(t.VPS, o.VPS) && bytes.Equal(t.SPS, o.SPS) && bytes.Equal(t.PPS, o.PPS)
}

// HasParams reports whether a video track has the parameter sets muxers need.
func (t *Track) HasParams() bool {
	switch t.Codec {
	case H264:
		return len(t.SPS) > 0 && len(t.PPS) > 0
	case H265:
		return len(t.VPS) > 0 && len(t.SPS) > 0 && len(t.PPS) > 0
	}
	return true
}

// Resolution returns width and height parsed from the SPS, if available.
func (t *Track) Resolution() (int, int) {
	switch t.Codec {
	case H264:
		var sps h264.SPS
		if len(t.SPS) > 0 && sps.Unmarshal(t.SPS) == nil {
			return sps.Width(), sps.Height()
		}
	case H265:
		var sps h265.SPS
		if len(t.SPS) > 0 && sps.Unmarshal(t.SPS) == nil {
			return sps.Width(), sps.Height()
		}
	}
	return 0, 0
}

// String is a short human description, e.g. "h264 1920x1080" or "aac 48000Hz 2ch".
func (t *Track) String() string {
	if t.Kind == Video {
		if w, h := t.Resolution(); w > 0 {
			return fmt.Sprintf("%s %dx%d", t.Codec, w, h)
		}
		return string(t.Codec)
	}
	return fmt.Sprintf("%s %dHz %dch", t.Codec, t.SampleRate, t.ChannelCount)
}

// Info is the JSON view of a track.
type Info struct {
	Index      int    `json:"index"`
	Kind       Kind   `json:"kind"`
	Codec      Codec  `json:"codec"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
	Summary    string `json:"summary"`
}

func (t *Track) Info(i int) Info {
	w, h := t.Resolution()
	return Info{Index: i, Kind: t.Kind, Codec: t.Codec, Width: w, Height: h,
		SampleRate: t.SampleRate, Channels: t.ChannelCount, Summary: t.String()}
}

// Describe summarises a track list, e.g. "h264 1920x1080 + aac 48000Hz 2ch".
func Describe(tracks []*Track) string {
	parts := make([]string, len(tracks))
	for i, t := range tracks {
		parts[i] = t.String()
	}
	return strings.Join(parts, " + ")
}

// Unit is one access unit: a video frame or an audio frame/packet. Units are shared by every
// reader and must never be modified after Stream.Write.
type Unit struct {
	Track int           // index into the stream's tracks
	PTS   time.Duration // presentation time on the stream timeline
	DTS   time.Duration // decode time (== PTS for audio and streams without B-frames)
	NTP   time.Time     // wall-clock time at ingest
	Key   bool          // random access point (always true for audio)
	// Payload. H.264/H.265: NALUs without start codes. AAC: one raw access unit.
	// Opus: one packet.
	Data [][]byte
	// Discontinuity marks the first unit after a source switch.
	Discontinuity bool
}

// Size is the payload size in bytes.
func (u *Unit) Size() int {
	n := 0
	for _, b := range u.Data {
		n += len(b)
	}
	return n
}

// DurationToTicks converts a stream time to clock ticks.
// It splits seconds from the remainder so long-running streams never overflow int64.
func DurationToTicks(d time.Duration, clockRate int) int64 {
	sec := int64(d / time.Second)
	rem := int64(d % time.Second)
	return sec*int64(clockRate) + rem*int64(clockRate)/int64(time.Second)
}

// TicksToDuration converts clock ticks to a stream time.
func TicksToDuration(ticks int64, clockRate int) time.Duration {
	sec := ticks / int64(clockRate)
	rem := ticks % int64(clockRate)
	return time.Duration(sec)*time.Second + time.Duration(rem)*time.Second/time.Duration(clockRate)
}
