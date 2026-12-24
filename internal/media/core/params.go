package core

import (
	"bytes"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
)

// IsKey reports whether a video access unit is a random access point.
func IsKey(c Codec, au [][]byte) bool {
	switch c {
	case H264:
		return h264.IsRandomAccess(au)
	case H265:
		return h265.IsRandomAccess(au)
	}
	return true
}

// extractParams returns any parameter sets carried in-band in a video access unit.
func extractParams(c Codec, au [][]byte) (vps, sps, pps []byte) {
	for _, n := range au {
		if len(n) == 0 {
			continue
		}
		switch c {
		case H264:
			switch h264.NALUType(n[0] & 0x1F) {
			case h264.NALUTypeSPS:
				sps = n
			case h264.NALUTypePPS:
				pps = n
			}
		case H265:
			switch h265.NALUType((n[0] >> 1) & 0x3F) {
			case h265.NALUType_VPS_NUT:
				vps = n
			case h265.NALUType_SPS_NUT:
				sps = n
			case h265.NALUType_PPS_NUT:
				pps = n
			}
		}
	}
	return vps, sps, pps
}

// NormalizeVideo keeps a video track's parameter sets current and makes every keyframe
// self-contained. It returns the (possibly updated) track and the access unit to publish.
//
// Sources such as RTMP and WebRTC send SPS/PPS only out-of-band; MPEG-TS, SRT and HLS need
// them in-band before each IDR. Prepending them here (a few dozen bytes, no decoding) means
// every muxer downstream works unchanged.
func NormalizeVideo(t *Track, au [][]byte) (*Track, [][]byte) {
	if t.Kind != Video || (t.Codec != H264 && t.Codec != H265) {
		return t, au
	}
	vps, sps, pps := extractParams(t.Codec, au)
	if (sps != nil && !bytes.Equal(sps, t.SPS)) || (pps != nil && !bytes.Equal(pps, t.PPS)) ||
		(vps != nil && !bytes.Equal(vps, t.VPS)) {
		nt := *t
		if vps != nil {
			nt.VPS = vps
		}
		if sps != nil {
			nt.SPS = sps
		}
		if pps != nil {
			nt.PPS = pps
		}
		t = &nt
	}
	if !IsKey(t.Codec, au) || sps != nil || !t.HasParams() {
		return t, au
	}
	out := make([][]byte, 0, len(au)+3)
	if t.Codec == H265 {
		out = append(out, t.VPS)
	}
	out = append(out, t.SPS, t.PPS)
	return t, append(out, au...)
}
