package mux

import (
	"errors"
	"fmt"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpmpeg4audio"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpsimpleaudio"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"

	"signalmedia.live/encoroute/internal/media/core"
)

// RTPTrack packetizes one core track.
type RTPTrack struct {
	Core   int
	Media  *description.Media
	Format format.Format
	Codec  core.Codec
	clock  int

	h264 *rtph264.Encoder
	h265 *rtph265.Encoder
	aac  *rtpmpeg4audio.Encoder
	opus *rtpsimpleaudio.Encoder
}

// NewRTPTracks builds RTP formats and encoders for the selected tracks.
// maxPayload > 0 caps H.264 packet size (WebRTC needs ~1200 bytes to stay under typical MTUs).
func NewRTPTracks(tracks []*core.Track, sel []int, maxPayload int) ([]*RTPTrack, error) {
	var out []*RTPTrack
	pt := uint8(96)
	for _, i := range sel {
		t := tracks[i]
		rt := &RTPTrack{Core: i, Codec: t.Codec, clock: t.ClockRate}
		var err error
		switch t.Codec {
		case core.H264:
			f := &format.H264{PayloadTyp: pt, SPS: t.SPS, PPS: t.PPS, PacketizationMode: 1}
			rt.Format, rt.Media = f, &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f}}
			if maxPayload > 0 {
				rt.h264 = &rtph264.Encoder{PayloadType: pt, PacketizationMode: 1, PayloadMaxSize: maxPayload}
				err = rt.h264.Init()
			} else {
				rt.h264, err = f.CreateEncoder()
			}
		case core.H265:
			f := &format.H265{PayloadTyp: pt, VPS: t.VPS, SPS: t.SPS, PPS: t.PPS}
			rt.Format, rt.Media = f, &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f}}
			rt.h265, err = f.CreateEncoder()
		case core.AAC:
			f := &format.MPEG4Audio{PayloadTyp: pt, Config: t.AACConfig, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3}
			rt.Format, rt.Media = f, &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{f}}
			rt.aac, err = f.CreateEncoder()
		case core.Opus:
			f := &format.Opus{PayloadTyp: pt, ChannelCount: t.ChannelCount}
			rt.Format, rt.Media = f, &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{f}}
			rt.opus, err = f.CreateEncoder()
			rt.clock = 48000
		default:
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, rt)
		pt++
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no tracks can be carried over RTP")
	}
	return out, nil
}

// Packetize turns a unit into RTP packets with timestamps on the stream timeline.
func (rt *RTPTrack) Packetize(u *core.Unit) ([]*rtp.Packet, error) {
	ts := uint32(core.DurationToTicks(u.PTS, rt.clock))
	var pkts []*rtp.Packet
	var err error
	switch rt.Codec {
	case core.H264:
		pkts, err = rt.h264.Encode(u.Data)
	case core.H265:
		pkts, err = rt.h265.Encode(u.Data)
	case core.AAC:
		pkts, err = rt.aac.Encode(u.Data)
	case core.Opus:
		var p *rtp.Packet
		p, err = rt.opus.Encode(u.Data[0])
		pkts = []*rtp.Packet{p}
	}
	if err != nil {
		return nil, err
	}
	for _, p := range pkts {
		p.Timestamp += ts // audio encoders set per-AU offsets; video encoders leave 0
	}
	return pkts, nil
}

// RTPIn depacketizes the RTP media of an RTSP session (or WebRTC track) into a source.
type RTPIn struct {
	Tracks []*core.Track
	Media  []*description.Media
	Format []format.Format
	sinks  []func(src *core.Source, pkt *rtp.Packet, pts int64)
}

// NewRTPIn prepares depacketizers for every supported format in a session description.
func NewRTPIn(desc *description.Session) (*RTPIn, error) {
	in := &RTPIn{}
	for _, m := range desc.Medias {
		for _, f := range m.Formats {
			if in.add(m, f) {
				break
			}
		}
	}
	if len(in.Tracks) == 0 {
		return nil, fmt.Errorf("no supported media (H.264, H.265, AAC, Opus)")
	}
	return in, nil
}

func tolerable(err error) bool {
	return errors.Is(err, rtph264.ErrMorePacketsNeeded) || errors.Is(err, rtph264.ErrNonStartingPacketAndNoPrevious) ||
		errors.Is(err, rtph265.ErrMorePacketsNeeded) || errors.Is(err, rtph265.ErrNonStartingPacketAndNoPrevious) ||
		errors.Is(err, rtpmpeg4audio.ErrMorePacketsNeeded)
}

func (in *RTPIn) add(m *description.Media, f format.Format) bool {
	i := len(in.Tracks)
	switch f := f.(type) {
	case *format.H264:
		dec, err := f.CreateDecoder()
		if err != nil {
			return false
		}
		var dtsx *h264.DTSExtractor
		in.Tracks = append(in.Tracks, &core.Track{Kind: core.Video, Codec: core.H264, ClockRate: 90000, SPS: f.SPS, PPS: f.PPS})
		in.sinks = append(in.sinks, func(src *core.Source, pkt *rtp.Packet, pts int64) {
			au, err := dec.Decode(pkt)
			if err != nil {
				return
			}
			if dtsx == nil {
				if !h264.IsRandomAccess(au) {
					return
				}
				dtsx = &h264.DTSExtractor{}
				dtsx.Initialize()
			}
			dts, err := dtsx.Extract(au, pts)
			if err != nil {
				return
			}
			src.WriteVideo(i, core.TicksToDuration(pts, 90000), core.TicksToDuration(dts, 90000), au)
		})
	case *format.H265:
		dec, err := f.CreateDecoder()
		if err != nil {
			return false
		}
		var dtsx *h265.DTSExtractor
		in.Tracks = append(in.Tracks, &core.Track{Kind: core.Video, Codec: core.H265, ClockRate: 90000, VPS: f.VPS, SPS: f.SPS, PPS: f.PPS})
		in.sinks = append(in.sinks, func(src *core.Source, pkt *rtp.Packet, pts int64) {
			au, err := dec.Decode(pkt)
			if err != nil {
				return
			}
			if dtsx == nil {
				if !h265.IsRandomAccess(au) {
					return
				}
				dtsx = &h265.DTSExtractor{}
				dtsx.Initialize()
			}
			dts, err := dtsx.Extract(au, pts)
			if err != nil {
				return
			}
			src.WriteVideo(i, core.TicksToDuration(pts, 90000), core.TicksToDuration(dts, 90000), au)
		})
	case *format.MPEG4Audio:
		if f.Config == nil {
			return false
		}
		dec, err := f.CreateDecoder()
		if err != nil {
			return false
		}
		rate := f.Config.SampleRate
		in.Tracks = append(in.Tracks, aacTrack(f.Config))
		in.sinks = append(in.sinks, func(src *core.Source, pkt *rtp.Packet, pts int64) {
			aus, err := dec.Decode(pkt)
			if err != nil {
				return
			}
			for j, au := range aus {
				src.WriteAudio(i, core.TicksToDuration(pts+int64(j*1024), rate), au)
			}
		})
	case *format.Opus:
		dec, err := f.CreateDecoder()
		if err != nil {
			return false
		}
		in.Tracks = append(in.Tracks, opusTrack(f.ChannelCount))
		in.sinks = append(in.sinks, func(src *core.Source, pkt *rtp.Packet, pts int64) {
			frame, err := dec.Decode(pkt)
			if err != nil {
				return
			}
			src.WriteAudio(i, core.TicksToDuration(pts, 48000), frame)
		})
	default:
		return false
	}
	in.Media = append(in.Media, m)
	in.Format = append(in.Format, f)
	return true
}

// Handle feeds one packet of media index i (as in Media) with its decoded PTS in clock ticks.
func (in *RTPIn) Handle(src *core.Source, i int, pkt *rtp.Packet, pts int64) {
	if i >= 0 && i < len(in.sinks) {
		in.sinks[i](src, pkt, pts)
	}
}

// Index returns the track index for a media, or -1.
func (in *RTPIn) Index(m *description.Media) int {
	for i, mm := range in.Media {
		if mm == m {
			return i
		}
	}
	return -1
}
