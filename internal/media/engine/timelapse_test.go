package engine

import (
	"testing"
	"time"

	"signalmedia.live/encoroute/internal/store"
)

func TestTimelapseActiveAt(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	day := &store.Timelapse{DayStart: "06:00", DayEnd: "20:00", Timezone: "America/Chicago"}
	night := &store.Timelapse{DayStart: "20:00", DayEnd: "06:00", Timezone: "UTC"}
	window := &store.Timelapse{StartAt: at("2026-12-01T00:00:00Z").UnixMilli(), EndAt: at("2026-12-02T00:00:00Z").UnixMilli(), Timezone: "UTC"}
	for _, c := range []struct {
		tl   *store.Timelapse
		when string
		want bool
	}{
		{day, "2026-12-23T13:00:00Z", true},  // 07:00 Chicago
		{day, "2026-12-23T11:00:00Z", false}, // 05:00 Chicago
		{day, "2026-12-24T02:30:00Z", false}, // 20:30 Chicago
		{night, "2026-12-23T23:00:00Z", true},
		{night, "2026-12-23T03:00:00Z", true},
		{night, "2026-12-23T12:00:00Z", false},
		{window, "2026-12-01T12:00:00Z", true},
		{window, "2026-12-02T00:00:00Z", false},
		{&store.Timelapse{Timezone: "UTC"}, "2026-12-23T12:00:00Z", true},
	} {
		if got := activeAt(c.tl, at(c.when)); got != c.want {
			t.Errorf("%+v at %s: got %v want %v", c.tl, c.when, got, c.want)
		}
	}
}

func TestExportPlan(t *testing.T) {
	r := ExportRequest{FPS: 30}
	if n, fps := r.Plan(900); n != 900 || fps != 30 {
		t.Errorf("fps plan: %d frames %v fps", n, fps)
	}
	r = ExportRequest{DurationS: 30} // 900 frames in 30 s = 30 fps
	if n, fps := r.Plan(900); n != 900 || fps != 30 {
		t.Errorf("duration plan: %d frames %v fps", n, fps)
	}
	r = ExportRequest{DurationS: 10} // 9000 frames in 10 s: cap at 60 fps by skipping frames
	n, fps := r.Plan(9000)
	if fps > 60 || r.Step < 15 || float64(n)/fps > 10.5 {
		t.Errorf("capped plan: %d frames %v fps step %d", n, fps, r.Step)
	}
	r = ExportRequest{FPS: 24, Step: 4}
	if n, _ := r.Plan(10); n != 3 {
		t.Errorf("step plan: %d frames", n)
	}
}

func TestValidHHMM(t *testing.T) {
	for s, want := range map[string]bool{"06:00": true, "23:59": true, "24:00": false, "6:0": false, "ab:cd": false, "": false} {
		if ValidHHMM(s) != want {
			t.Errorf("%q", s)
		}
	}
}
