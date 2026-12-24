package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"signalmedia.live/encoroute/internal/media/core"
)

// AudioMap is a route's audio routing (ARCHITECTURE §3.6). src_track counts the input's audio
// tracks only (0 = first audio track); src_ch counts channels within that track.
type AudioMap struct {
	Tracks []AudioMapTrack `json:"tracks"`
}

type AudioMapTrack struct {
	Name       string            `json:"name,omitempty"`
	Codec      string            `json:"codec,omitempty"` // copy (default) | aac | opus | mp3 | ac3
	Bitrate    int               `json:"bitrate,omitempty"`
	SampleRate int               `json:"sample_rate,omitempty"`
	Layout     string            `json:"layout,omitempty"` // mono | stereo | 5.1 | ... (default from channel count)
	Channels   []AudioMapChannel `json:"channels"`
}

type AudioMapChannel struct {
	SrcTrack int     `json:"src_track"`
	SrcCh    int     `json:"src_ch"`
	GainDB   float64 `json:"gain_db,omitempty"`
}

// ParseAudioMap decodes and structurally validates a route's audio_map (nil for none).
func ParseAudioMap(raw json.RawMessage) (*AudioMap, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var m AudioMap
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("audio_map: %w", err)
	}
	if len(m.Tracks) == 0 {
		return nil, fmt.Errorf("audio_map: tracks must not be empty (omit audio_map to carry every track)")
	}
	if len(m.Tracks) > 16 {
		return nil, fmt.Errorf("audio_map: at most 16 tracks")
	}
	for i, t := range m.Tracks {
		switch t.Codec {
		case "", "copy", "aac", "opus", "mp3", "ac3":
		default:
			return nil, fmt.Errorf("audio_map.tracks[%d].codec must be copy, aac, opus, mp3 or ac3", i)
		}
		if len(t.Channels) == 0 || len(t.Channels) > 8 {
			return nil, fmt.Errorf("audio_map.tracks[%d].channels must list 1 to 8 channels", i)
		}
		for j, c := range t.Channels {
			if c.SrcTrack < 0 || c.SrcTrack > 15 || c.SrcCh < 0 || c.SrcCh > 15 {
				return nil, fmt.Errorf("audio_map.tracks[%d].channels[%d]: src_track and src_ch must be 0-15", i, j)
			}
			if c.GainDB < -60 || c.GainDB > 24 {
				return nil, fmt.Errorf("audio_map.tracks[%d].channels[%d].gain_db must be between -60 and 24", i, j)
			}
		}
		if t.Bitrate < 0 || t.Bitrate > 1_000_000 {
			return nil, fmt.Errorf("audio_map.tracks[%d].bitrate out of range", i)
		}
		if t.Layout != "" && layoutChannels(t.Layout) != len(t.Channels) {
			return nil, fmt.Errorf("audio_map.tracks[%d]: layout %q needs %d channels, %d given", i, t.Layout, layoutChannels(t.Layout), len(t.Channels))
		}
	}
	return &m, nil
}

func layoutChannels(l string) int {
	switch l {
	case "mono":
		return 1
	case "stereo":
		return 2
	case "2.1", "3.0":
		return 3
	case "quad", "4.0":
		return 4
	case "5.0":
		return 5
	case "5.1":
		return 6
	case "7.1":
		return 8
	}
	var n int
	if _, err := fmt.Sscanf(l, "%dc", &n); err == nil {
		return n
	}
	return -1
}

func (t AudioMapTrack) layout() string {
	if t.Layout != "" {
		return t.Layout
	}
	switch len(t.Channels) {
	case 1:
		return "mono"
	case 2:
		return "stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	}
	return fmt.Sprintf("%dc", len(t.Channels))
}

// audioTracks returns the core indexes of the audio tracks, in order.
func audioTracks(tracks []*core.Track) []int {
	var out []int
	for i, t := range tracks {
		if t.Kind == core.Audio {
			out = append(out, i)
		}
	}
	return out
}

// selection reports whether the map only picks and orders whole tracks unchanged, which needs no
// processing at all. It returns the core track order to carry (video first, then mapped audio).
func (m *AudioMap) selection(tracks []*core.Track) ([]int, bool) {
	aud := audioTracks(tracks)
	var order []int
	for i, t := range tracks {
		if t.Kind == core.Video {
			order = append(order, i)
		}
	}
	for _, mt := range m.Tracks {
		s := mt.Channels[0].SrcTrack
		if s >= len(aud) {
			return nil, false
		}
		src := tracks[aud[s]]
		if mt.Codec != "" && mt.Codec != "copy" && mt.Codec != string(src.Codec) {
			return nil, false
		}
		if len(mt.Channels) != src.ChannelCount || mt.SampleRate != 0 && mt.SampleRate != src.SampleRate {
			return nil, false
		}
		for j, c := range mt.Channels {
			if c.SrcTrack != s || c.SrcCh != j || c.GainDB != 0 {
				return nil, false
			}
		}
		order = append(order, aud[s])
	}
	return order, true
}

// check verifies the map against the live tracks.
func (m *AudioMap) check(tracks []*core.Track) error {
	aud := audioTracks(tracks)
	for i, mt := range m.Tracks {
		for _, c := range mt.Channels {
			if c.SrcTrack >= len(aud) {
				return fmt.Errorf("audio map track %d uses audio track %d, but the input has %d audio track(s)", i, c.SrcTrack, len(aud))
			}
			if n := tracks[aud[c.SrcTrack]].ChannelCount; c.SrcCh >= n {
				return fmt.Errorf("audio map track %d uses channel %d of audio track %d, which has %d channel(s)", i, c.SrcCh, c.SrcTrack, n)
			}
		}
	}
	return nil
}

// filters builds one filtergraph chain per output track: merge the source tracks it uses, then
// pan the channels it wants (with gains) into its layout. Labels are [a0], [a1], ...
func (m *AudioMap) filters(tracks []*core.Track, loudnorm bool) []string {
	aud := audioTracks(tracks)
	var chains []string
	for j, mt := range m.Tracks {
		var used []int // source audio tracks, in first-use order
		base := map[int]int{}
		for _, c := range mt.Channels {
			if _, ok := base[c.SrcTrack]; !ok {
				base[c.SrcTrack] = 0
				used = append(used, c.SrcTrack)
			}
		}
		off := 0
		var in strings.Builder
		for _, s := range used {
			base[s] = off
			off += max(tracks[aud[s]].ChannelCount, 1)
			fmt.Fprintf(&in, "[0:a:%d]", s)
		}
		chain := in.String()
		if len(used) > 1 {
			chain += fmt.Sprintf("amerge=inputs=%d,", len(used))
		}
		var pan []string
		for k, c := range mt.Channels {
			src := fmt.Sprintf("c%d", base[c.SrcTrack]+c.SrcCh)
			if c.GainDB != 0 {
				src = fmt.Sprintf("%.4f*%s", math.Pow(10, c.GainDB/20), src)
			}
			pan = append(pan, fmt.Sprintf("c%d=%s", k, src))
		}
		chain += "pan=" + mt.layout() + "|" + strings.Join(pan, "|")
		if loudnorm {
			chain += ",loudnorm=I=-23:LRA=7:TP=-2"
		}
		chains = append(chains, fmt.Sprintf("%s[a%d]", chain, j))
	}
	return chains
}
