package engine

import (
	"testing"
	"time"

	"signalmedia.live/encoroute/internal/store"
)

func TestParseMediaOptions(t *testing.T) {
	o, err := ParseMediaOptions([]byte(`{"items":["a","b"]}`))
	if err != nil || o.Start != "restart" || o.AtEnd != "loop" {
		t.Fatalf("defaults: %+v %v", o, err)
	}
	for _, bad := range []string{`{}`, `{"items":[]}`, `{"items":["a"],"start":"x"}`, `{"items":["a"],"at_end":"x"}`, `{"items":["a"],"nope":1}`} {
		if _, err := ParseMediaOptions([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestLivePosition(t *testing.T) {
	items := []*store.MediaItem{{DurationMS: 10_000}, {DurationMS: 20_000}}
	cases := []struct {
		since time.Duration
		loop  bool
		idx   int
		pos   int64
	}{
		{0, true, 0, 0},
		{5 * time.Second, true, 0, 5000},
		{15 * time.Second, true, 1, 5000},
		{35 * time.Second, true, 0, 5000}, // wrapped
		{35 * time.Second, false, 2, 0},   // finished
		{29_800 * time.Millisecond, true, 0, 0},
	}
	for _, c := range cases {
		i, p := livePosition(items, c.since, c.loop)
		if i != c.idx || p != c.pos {
			t.Errorf("since %v loop %v: got %d/%d want %d/%d", c.since, c.loop, i, p, c.idx, c.pos)
		}
	}
}

func TestPlanMedia(t *testing.T) {
	pr := func(streams ...probeStream) *probeResult { return &probeResult{Streams: streams} }
	h264 := probeStream{CodecType: "video", CodecName: "h264", PixFmt: "yuv420p"}
	prores := probeStream{CodecType: "video", CodecName: "prores", PixFmt: "yuv422p10le"}
	aac48 := probeStream{Index: 1, CodecType: "audio", CodecName: "aac", SampleRate: "48000", Channels: 2}
	mp3 := probeStream{CodecType: "audio", CodecName: "mp3", SampleRate: "44100", Channels: 2}
	cover := probeStream{CodecType: "video", CodecName: "mjpeg"}
	cover.Disposition.AttachedPic = 1

	if p, _ := planMedia(pr(h264, aac48), "original"); !p.copyVideo || !p.copyAudio || p.kind != "video" {
		t.Errorf("h264+aac should copy both: %+v", p)
	}
	if p, _ := planMedia(pr(h264, aac48), "normalize"); p.copyAudio {
		t.Error("normalizing must re-encode the audio")
	}
	if p, _ := planMedia(pr(prores, aac48), "original"); p.copyVideo {
		t.Error("prores must be converted")
	}
	if p, _ := planMedia(pr(h264), "original"); !p.silentAudio {
		t.Error("video without sound gets a silent track")
	}
	if p, _ := planMedia(pr(mp3, cover), "original"); p.kind != "audio" || p.copyAudio || p.video != nil || p.ext != ".m4a" {
		t.Errorf("mp3 with cover art is an audio item: %+v", p)
	}
	if _, err := planMedia(pr(), "original"); err == nil {
		t.Error("empty file accepted")
	}
}

func TestSplitADTS(t *testing.T) {
	frame := func(payload ...byte) []byte {
		n := 7 + len(payload)
		h := []byte{0xFF, 0xF1, 0x50, 0x80 | byte(n>>11)&0x03, byte(n >> 3), byte(n&7)<<5 | 0x1F, 0xFC}
		return append(h, payload...)
	}
	b := append(frame(1, 2, 3), frame(4, 5)...)
	got := splitADTS(b)
	if len(got) != 2 || len(got[0]) != 3 || got[1][1] != 5 {
		t.Fatalf("got %v", got)
	}
}
