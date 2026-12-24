package mux

import (
	"bufio"
	"fmt"
	"io"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/opus"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	tcodecs "github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"

	"signalmedia.live/encoroute/internal/media/core"
)

const tsClock = 90000

// unwrapper turns 33-bit MPEG-TS timestamps into a monotonic timeline.
type unwrapper struct {
	d    mpegts.TimeDecoder
	init bool
}

func (u *unwrapper) decode(ts int64) int64 {
	if !u.init {
		u.d.Initialize()
		u.init = true
	}
	return u.d.Decode(ts)
}

// ReadTS demuxes an MPEG-TS byte stream (SRT, ffmpeg pipes) into a source. attach is called
// once with the supported tracks. It returns when the reader fails or ends.
func ReadTS(r io.Reader, attach func([]*core.Track) (*core.Source, error)) error {
	tr := &mpegts.Reader{R: r}
	if err := tr.Initialize(); err != nil {
		return err
	}
	tr.OnDecodeError(func(error) {})
	// One clock for the whole programme keeps audio and video in sync across a wrap.
	clock := &unwrapper{}
	var tracks []*core.Track
	var binders []func(src *core.Source)
	for _, tt := range tr.Tracks() {
		i := len(tracks)
		switch c := tt.Codec.(type) {
		case *tcodecs.H264, *tcodecs.H265:
			codec := core.H264
			if _, ok := c.(*tcodecs.H265); ok {
				codec = core.H265
			}
			tracks = append(tracks, &core.Track{Kind: core.Video, Codec: codec, ClockRate: tsClock})
			cb := func(src *core.Source) func(pts, dts int64, au [][]byte) error {
				return func(pts, dts int64, au [][]byte) error {
					d := clock.decode(dts)
					p := d + wrapDiff(pts-dts)
					src.WriteVideo(i, core.TicksToDuration(p, tsClock), core.TicksToDuration(d, tsClock), au)
					return nil
				}
			}
			if codec == core.H264 {
				binders = append(binders, func(src *core.Source) { tr.OnDataH264(tt, cb(src)) })
			} else {
				binders = append(binders, func(src *core.Source) { tr.OnDataH265(tt, cb(src)) })
			}
		case *tcodecs.MPEG4Audio:
			cfg := c.Config
			tracks = append(tracks, aacTrack(&cfg))
			binders = append(binders, func(src *core.Source) {
				tr.OnDataMPEG4Audio(tt, func(pts int64, aus [][]byte) error {
					p := core.TicksToDuration(clock.decode(pts), tsClock)
					for j, au := range aus {
						src.WriteAudio(i, p+core.TicksToDuration(int64(j*1024), cfg.SampleRate), au)
					}
					return nil
				})
			})
		case *tcodecs.Opus:
			ch := c.ChannelCount //nolint:staticcheck // Desc is optional; the deprecated field is always set
			if ch == 0 {
				ch = 2
			}
			tracks = append(tracks, opusTrack(ch))
			binders = append(binders, func(src *core.Source) {
				tr.OnDataOpus(tt, func(pts int64, pkts [][]byte) error {
					p := core.TicksToDuration(clock.decode(pts), tsClock)
					for _, pkt := range pkts {
						src.WriteAudio(i, p, pkt)
						p += opus.PacketDuration(pkt)
					}
					return nil
				})
			})
		}
	}
	if len(tracks) == 0 {
		return fmt.Errorf("no supported tracks in MPEG-TS (H.264, H.265, AAC, Opus)")
	}
	src, err := attach(tracks)
	if err != nil {
		return err
	}
	defer src.Detach()
	for _, b := range binders {
		b(src)
	}
	for {
		if err := tr.Read(); err != nil {
			return err
		}
	}
}

// wrapDiff interprets a 33-bit PTS-DTS difference.
func wrapDiff(d int64) int64 {
	const mod = int64(1) << 33
	d %= mod
	if d < 0 {
		d += mod
	}
	if d > mod/2 {
		d -= mod
	}
	return d
}

// TSOut writes selected core tracks as MPEG-TS.
type TSOut struct {
	w      *mpegts.Writer
	bw     *bufio.Writer
	tracks map[int]*mpegts.Track
	codecs map[int]core.Codec
}

// NewTSOut creates an MPEG-TS writer. chunk is the write size: 1316 (7×188) for SRT, larger for pipes.
func NewTSOut(w io.Writer, tracks []*core.Track, sel []int, chunk int) (*TSOut, error) {
	o := &TSOut{bw: bufio.NewWriterSize(w, chunk), tracks: map[int]*mpegts.Track{}, codecs: map[int]core.Codec{}}
	var list []*mpegts.Track
	for _, i := range sel {
		t := tracks[i]
		var c tcodecs.Codec
		switch t.Codec {
		case core.H264:
			c = &tcodecs.H264{}
		case core.H265:
			c = &tcodecs.H265{}
		case core.AAC:
			c = &tcodecs.MPEG4Audio{Config: *t.AACConfig}
		case core.Opus:
			c = &tcodecs.Opus{ChannelCount: t.ChannelCount} //nolint:staticcheck
		default:
			continue
		}
		mt := &mpegts.Track{Codec: c}
		o.tracks[i], o.codecs[i] = mt, t.Codec
		list = append(list, mt)
	}
	o.w = &mpegts.Writer{W: o.bw, Tracks: list}
	if err := o.w.Initialize(); err != nil {
		return nil, err
	}
	return o, nil
}

// Write muxes one unit and flushes whole TS packets.
func (o *TSOut) Write(u *core.Unit) error {
	mt, ok := o.tracks[u.Track]
	if !ok {
		return nil
	}
	pts, dts := core.DurationToTicks(u.PTS, tsClock), core.DurationToTicks(u.DTS, tsClock)
	var err error
	switch o.codecs[u.Track] {
	case core.H264:
		err = o.w.WriteH264(mt, pts, dts, u.Data)
	case core.H265:
		err = o.w.WriteH265(mt, pts, dts, u.Data)
	case core.AAC:
		err = o.w.WriteMPEG4Audio(mt, pts, u.Data)
	case core.Opus:
		err = o.w.WriteOpus(mt, pts, u.Data)
	}
	if err != nil {
		return err
	}
	return o.bw.Flush()
}
