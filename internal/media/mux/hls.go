package mux

import (
	"fmt"
	"time"

	"github.com/bluenviron/gohlslib/v2"
	hcodecs "github.com/bluenviron/gohlslib/v2/pkg/codecs"

	"signalmedia.live/encoroute/internal/media/core"
)

// HLSOut wraps a gohlslib muxer (fMP4 HLS or LL-HLS) fed from core units.
type HLSOut struct {
	M      *gohlslib.Muxer
	tracks map[int]*gohlslib.Track
	codecs map[int]core.Codec
	clocks map[int]int
}

// NewHLSOut creates and starts a muxer for the selected tracks.
func NewHLSOut(tracks []*core.Track, sel []int, lowLatency bool) (*HLSOut, error) {
	o := &HLSOut{tracks: map[int]*gohlslib.Track{}, codecs: map[int]core.Codec{}, clocks: map[int]int{}}
	var list []*gohlslib.Track
	for _, i := range sel {
		t := tracks[i]
		var ht *gohlslib.Track
		switch t.Codec {
		case core.H264:
			ht = &gohlslib.Track{Codec: &hcodecs.H264{SPS: t.SPS, PPS: t.PPS}, ClockRate: 90000}
		case core.H265:
			ht = &gohlslib.Track{Codec: &hcodecs.H265{VPS: t.VPS, SPS: t.SPS, PPS: t.PPS}, ClockRate: 90000}
		case core.AAC:
			ht = &gohlslib.Track{Codec: &hcodecs.MPEG4Audio{Config: *t.AACConfig}, ClockRate: t.SampleRate}
		case core.Opus:
			ht = &gohlslib.Track{Codec: &hcodecs.Opus{ChannelCount: t.ChannelCount}, ClockRate: 48000}
		default:
			continue
		}
		o.tracks[i], o.codecs[i], o.clocks[i] = ht, t.Codec, ht.ClockRate
		list = append(list, ht)
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("no tracks can be carried over HLS")
	}
	m := &gohlslib.Muxer{Tracks: list, SegmentCount: 7}
	if lowLatency {
		m.Variant = gohlslib.MuxerVariantLowLatency
		m.SegmentMinDuration = time.Second
		m.PartMinDuration = 200 * time.Millisecond
	} else {
		m.Variant = gohlslib.MuxerVariantFMP4
		m.SegmentMinDuration = 2 * time.Second
	}
	if err := m.Start(); err != nil {
		return nil, err
	}
	o.M = m
	return o, nil
}

// Write muxes one unit.
func (o *HLSOut) Write(u *core.Unit) error {
	ht, ok := o.tracks[u.Track]
	if !ok {
		return nil
	}
	pts := core.DurationToTicks(u.PTS, o.clocks[u.Track])
	ntp := u.NTP
	if ntp.IsZero() {
		ntp = time.Now()
	}
	switch o.codecs[u.Track] {
	case core.H264:
		return o.M.WriteH264(ht, ntp, pts, u.Data)
	case core.H265:
		return o.M.WriteH265(ht, ntp, pts, u.Data)
	case core.AAC:
		return o.M.WriteMPEG4Audio(ht, ntp, pts, u.Data)
	case core.Opus:
		return o.M.WriteOpus(ht, ntp, pts, u.Data)
	}
	return nil
}

// Close stops the muxer.
func (o *HLSOut) Close() { o.M.Close() }

// HLSTracks maps tracks reported by an HLS client to core tracks and returns binders that
// register the client's data callbacks.
func HLSTracks(c *gohlslib.Client, ts []*gohlslib.Track) ([]*core.Track, []func(src *core.Source)) {
	var tracks []*core.Track
	var binders []func(src *core.Source)
	for _, ht := range ts {
		i, clock := len(tracks), ht.ClockRate
		switch cc := ht.Codec.(type) {
		case *hcodecs.H264, *hcodecs.H265:
			t := &core.Track{Kind: core.Video, Codec: core.H264, ClockRate: 90000}
			if h, ok := cc.(*hcodecs.H264); ok {
				t.SPS, t.PPS = h.SPS, h.PPS
			} else {
				h5 := cc.(*hcodecs.H265)
				t.Codec, t.VPS, t.SPS, t.PPS = core.H265, h5.VPS, h5.SPS, h5.PPS
			}
			tracks = append(tracks, t)
			binders = append(binders, func(src *core.Source) {
				c.OnDataH26x(ht, func(pts, dts int64, au [][]byte) {
					src.WriteVideo(i, core.TicksToDuration(pts, clock), core.TicksToDuration(dts, clock), au)
				})
			})
		case *hcodecs.MPEG4Audio:
			cfg := cc.Config
			tracks = append(tracks, aacTrack(&cfg))
			binders = append(binders, func(src *core.Source) {
				c.OnDataMPEG4Audio(ht, func(pts int64, aus [][]byte) {
					for j, au := range aus {
						src.WriteAudio(i, core.TicksToDuration(pts+int64(j*1024), clock), au)
					}
				})
			})
		case *hcodecs.Opus:
			tracks = append(tracks, opusTrack(cc.ChannelCount))
			binders = append(binders, func(src *core.Source) {
				c.OnDataOpus(ht, func(pts int64, pkts [][]byte) {
					for _, p := range pkts {
						src.WriteAudio(i, core.TicksToDuration(pts, clock), p)
					}
				})
			})
		}
	}
	return tracks, binders
}
