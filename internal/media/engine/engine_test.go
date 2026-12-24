package engine

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/store"
)

func src(audio ...*core.Track) []*core.Track {
	return append([]*core.Track{{Kind: core.Video, Codec: core.H264, ClockRate: 90000}}, audio...)
}

func aac(ch int) *core.Track {
	return &core.Track{Kind: core.Audio, Codec: core.AAC, ClockRate: 48000, SampleRate: 48000, ChannelCount: ch}
}

func TestPlanNeverEncodesVideo(t *testing.T) {
	hevc := []*core.Track{{Kind: core.Video, Codec: core.H265, ClockRate: 90000}, aac(2)}
	p := PlanFor("whep", hevc, false, nil)
	if p.OK() || p.Mode != "copy" || !strings.Contains(p.Suggest, "llhls") {
		t.Fatalf("HEVC over WebRTC must be incompatible with an LL-HLS suggestion, got %+v", p)
	}
	if p := PlanFor("whep", src(aac(2)), true, nil); p.OK() {
		t.Fatal("B-frames over WebRTC must be incompatible")
	}
}

func TestPlanAudioConversion(t *testing.T) {
	p := PlanFor("whep", src(aac(2)), false, nil)
	if !p.OK() || p.AudioConvert != "opus" {
		t.Fatalf("AAC over WebRTC should request an Opus conversion, got %+v", p)
	}
	opus := &core.Track{Kind: core.Audio, Codec: core.Opus, ClockRate: 48000, ChannelCount: 2}
	if p := PlanFor("rtmp", src(opus), false, nil); p.AudioConvert != "aac" {
		t.Fatalf("Opus over RTMP should convert to AAC, got %+v", p)
	}
	if p := PlanFor("srt", src(aac(2)), true, nil); p.AudioConvert != "" || len(p.Sel) != 2 {
		t.Fatalf("SRT carries everything as-is, got %+v", p)
	}
	// Track order chooses the audio track RTMP carries.
	p = PlanFor("rtmp", src(aac(2), aac(2)), false, []int{0, 2})
	if !slices.Equal(p.Sel, []int{0, 2}) {
		t.Fatalf("order not honoured: %v", p.Sel)
	}
}

func TestAudioMap(t *testing.T) {
	tracks := src(aac(4))
	m, err := ParseAudioMap(json.RawMessage(`{"tracks":[
		{"name":"Program","channels":[{"src_track":0,"src_ch":0},{"src_track":0,"src_ch":1}]},
		{"name":"Commentary","codec":"aac","channels":[{"src_track":0,"src_ch":2,"gain_db":-6},{"src_track":0,"src_ch":3}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.selection(tracks); ok {
		t.Fatal("splitting channels is not a plain selection")
	}
	f := m.filters(tracks, false)
	if len(f) != 2 || f[0] != "[0:a:0]pan=stereo|c0=c0|c1=c1[a0]" || !strings.HasPrefix(f[1], "[0:a:0]pan=stereo|c0=0.5012*c2|c1=c3") {
		t.Fatalf("filters %q", f)
	}
	// Whole tracks only: no processing at all.
	two := src(aac(2), aac(2))
	sel, _ := ParseAudioMap(json.RawMessage(`{"tracks":[{"channels":[{"src_track":1,"src_ch":0},{"src_track":1,"src_ch":1}]}]}`))
	order, ok := sel.selection(two)
	if !ok || !slices.Equal(order, []int{0, 2}) {
		t.Fatalf("selection %v %v", order, ok)
	}
	if err := m.check(two); err == nil {
		t.Fatal("channel 2 of a stereo track must be rejected")
	}
	if _, err := ParseAudioMap(json.RawMessage(`{"tracks":[{"layout":"stereo","channels":[{"src_track":0,"src_ch":0}]}]}`)); err == nil {
		t.Fatal("layout/channel mismatch must be rejected")
	}
}

func TestFFmpegArgs(t *testing.T) {
	e := &Engine{}
	e.caps.once.Do(func() {})
	e.caps.c = Capabilities{Encoders: map[string]bool{"libx264": true, "libopus": true, "aac": true}}
	// Audio-only conversion copies video.
	args, err := e.ffmpegArgs(procSpec{AudioCodec: "opus"}, src(aac(2)), 30)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(args, " ")
	if !strings.Contains(s, "-map 0:v -c:v copy") || !strings.Contains(s, "-c:a:0 libopus") || strings.Contains(s, "libx264") {
		t.Fatalf("audio conversion args: %s", s)
	}
	// A two-rung ladder decodes once (split) and encodes twice; a copy rung is passed through.
	p := &store.Profile{Name: "L", HWAccel: "auto", Renditions: []*store.Rendition{
		{Name: "720p", VideoCodec: "h264", Width: 1280, Height: 720, Bitrate: 3_000_000, GOPSeconds: 2, RateControl: "cbr"},
		{Name: "360p", VideoCodec: "h264", Width: 640, Height: 360, FPS: "15", Bitrate: 600_000, GOPSeconds: 2, RateControl: "cbr"},
		{Name: "src", VideoCodec: "copy"}}}
	args, err = e.ffmpegArgs(procSpec{Profile: p}, src(aac(2)), 30)
	if err != nil {
		t.Fatal(err)
	}
	s = strings.Join(args, " ")
	for _, want := range []string{"split=2[s0][s1]", "-c:v:0 libx264", "-c:v:1 libx264", "-c:v:2 copy", "fps=15", "-g:v:1 30", "-c:a:0 copy"} {
		if !strings.Contains(s, want) {
			t.Fatalf("ladder args missing %q: %s", want, s)
		}
	}
	// Asking for hardware that is not there fails clearly instead of silently using the CPU.
	p.HWAccel = "nvenc"
	if _, err := e.ffmpegArgs(procSpec{Profile: p}, src(aac(2)), 30); err == nil || !strings.Contains(err.Error(), "nvenc") {
		t.Fatalf("missing nvenc not reported: %v", err)
	}
}

func TestConformParams(t *testing.T) {
	if fpsString(29.96) != "30000/1001" || fpsString(59.9) != "60000/1001" || fpsString(25.1) != "25" {
		t.Fatal("fps snapping")
	}
	a, _ := paramsFor([]*core.Track{aac(2)}, 0)
	b, _ := paramsFor([]*core.Track{aac(6)}, 0)
	if a.hash() == b.hash() {
		t.Fatal("different audio layouts must conform separately")
	}
}
