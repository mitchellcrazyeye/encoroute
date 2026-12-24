// Package mux converts between Encoroute's internal stream model (core) and each protocol
// library's types. Everything here re-wraps the same bytes: there is no decoding.
package mux

import (
	"fmt"
	"time"

	"github.com/bluenviron/gortmplib"
	rcodecs "github.com/bluenviron/gortmplib/pkg/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/opus"

	"signalmedia.live/encoroute/internal/media/core"
)

// BindRTMPReader maps an RTMP publisher's tracks to core tracks. attach is called once with
// the supported tracks; the reader's callbacks then write into the returned source.
func BindRTMPReader(r *gortmplib.Reader, attach func([]*core.Track) (*core.Source, error)) (*core.Source, error) {
	var tracks []*core.Track
	var binders []func(src *core.Source)
	for _, rt := range r.Tracks() {
		i := len(tracks)
		switch c := rt.Codec.(type) {
		case *rcodecs.H264:
			tracks = append(tracks, &core.Track{Kind: core.Video, Codec: core.H264, ClockRate: 90000, SPS: c.SPS, PPS: c.PPS})
			binders = append(binders, func(src *core.Source) {
				r.OnDataH264(rt, func(pts, dts time.Duration, au [][]byte) { src.WriteVideo(i, pts, dts, au) })
			})
		case *rcodecs.H265:
			tracks = append(tracks, &core.Track{Kind: core.Video, Codec: core.H265, ClockRate: 90000, VPS: c.VPS, SPS: c.SPS, PPS: c.PPS})
			binders = append(binders, func(src *core.Source) {
				r.OnDataH265(rt, func(pts, dts time.Duration, au [][]byte) { src.WriteVideo(i, pts, dts, au) })
			})
		case *rcodecs.MPEG4Audio:
			if c.Config == nil {
				continue
			}
			tracks = append(tracks, aacTrack(c.Config))
			binders = append(binders, func(src *core.Source) {
				r.OnDataMPEG4Audio(rt, func(pts time.Duration, au []byte) { src.WriteAudio(i, pts, au) })
			})
		case *rcodecs.Opus:
			ch := 2
			if c.IDHeader != nil && c.IDHeader.ChannelCount > 0 {
				ch = int(c.IDHeader.ChannelCount)
			}
			tracks = append(tracks, opusTrack(ch))
			binders = append(binders, func(src *core.Source) {
				r.OnDataOpus(rt, func(pts time.Duration, pkt []byte) { src.WriteAudio(i, pts, pkt) })
			})
		}
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("no supported tracks (H.264, H.265, AAC, Opus)")
	}
	src, err := attach(tracks)
	if err != nil {
		return nil, err
	}
	for _, b := range binders {
		b(src)
	}
	return src, nil
}

func aacTrack(c *mpeg4audio.AudioSpecificConfig) *core.Track {
	return &core.Track{Kind: core.Audio, Codec: core.AAC, ClockRate: c.SampleRate, AACConfig: c,
		SampleRate: c.SampleRate, ChannelCount: c.ChannelCount}
}

func opusTrack(ch int) *core.Track {
	return &core.Track{Kind: core.Audio, Codec: core.Opus, ClockRate: 48000, SampleRate: 48000, ChannelCount: ch}
}

// RTMPOut writes selected core tracks to an RTMP connection.
type RTMPOut struct {
	W      *gortmplib.Writer
	tracks map[int]*gortmplib.Track
	codecs map[int]core.Codec
}

// NewRTMPOut builds the RTMP tracks for the selected core tracks and initialises the writer.
func NewRTMPOut(conn gortmplib.Conn, tracks []*core.Track, sel []int) (*RTMPOut, error) {
	o := &RTMPOut{tracks: map[int]*gortmplib.Track{}, codecs: map[int]core.Codec{}}
	var list []*gortmplib.Track
	for _, i := range sel {
		t := tracks[i]
		var rt *gortmplib.Track
		switch t.Codec {
		case core.H264:
			rt = &gortmplib.Track{Codec: &rcodecs.H264{SPS: t.SPS, PPS: t.PPS}}
		case core.H265:
			rt = &gortmplib.Track{Codec: &rcodecs.H265{VPS: t.VPS, SPS: t.SPS, PPS: t.PPS}}
		case core.AAC:
			rt = &gortmplib.Track{Codec: &rcodecs.MPEG4Audio{Config: t.AACConfig}}
		case core.Opus:
			rt = &gortmplib.Track{Codec: &rcodecs.Opus{IDHeader: &opus.IDHeader{Version: 1,
				ChannelCount: uint8(t.ChannelCount), InputSampleRate: 48000}}}
		default:
			continue
		}
		o.tracks[i], o.codecs[i] = rt, t.Codec
		list = append(list, rt)
	}
	o.W = &gortmplib.Writer{Conn: conn, Tracks: list}
	if err := o.W.Initialize(); err != nil {
		return nil, err
	}
	return o, nil
}

// Write sends one unit (units on unselected tracks are ignored).
func (o *RTMPOut) Write(u *core.Unit) error {
	rt, ok := o.tracks[u.Track]
	if !ok {
		return nil
	}
	switch o.codecs[u.Track] {
	case core.H264:
		return o.W.WriteH264(rt, u.PTS, u.DTS, u.Data)
	case core.H265:
		return o.W.WriteH265(rt, u.PTS, u.DTS, u.Data)
	case core.AAC:
		return o.W.WriteMPEG4Audio(rt, u.PTS, u.Data[0])
	case core.Opus:
		return o.W.WriteOpus(rt, u.PTS, u.Data[0])
	}
	return nil
}
