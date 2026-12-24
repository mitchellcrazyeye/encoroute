package api_test

import (
	"fmt"
	"net/http"
	"testing"
)

func TestTimelapseCRUDAndValidation(t *testing.T) {
	e := newEnv(t)
	c := e.owner()
	in := c.must(http.StatusCreated, "POST", "/api/v1/inputs", map[string]any{"name": "Cam", "mode": "push", "protocol": "rtmp"})
	rt := c.must(http.StatusCreated, "POST", "/api/v1/routes", map[string]any{"input_id": in["id"]})

	for _, bad := range []map[string]any{
		{"route_id": "nope"},
		{"route_id": rt["id"], "interval_s": 0},
		{"route_id": rt["id"], "format": "gif"},
		{"route_id": rt["id"], "day_start": "06:00"},
		{"route_id": rt["id"], "day_start": "25:00", "day_end": "06:00"},
		{"route_id": rt["id"], "timezone": "Mars/Olympus"},
		{"route_id": rt["id"], "start_at": 2000, "end_at": 1000},
	} {
		if code, body := c.do("POST", "/api/v1/timelapses", bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%v: got %d %v", bad, code, body)
		}
	}

	tl := c.must(http.StatusCreated, "POST", "/api/v1/timelapses", map[string]any{
		"route_id": rt["id"], "name": "Site", "interval_s": 10, "format": "png", "day_start": "06:00", "day_end": "20:00", "timezone": "America/Chicago"})
	id := tl["id"].(string)
	if tl["format"] != "png" || tl["interval_s"].(float64) != 10 || tl["status"] == nil {
		t.Fatalf("created: %v", tl)
	}
	// A GET'd timelapse can be sent back as is.
	got := c.must(http.StatusOK, "GET", "/api/v1/timelapses/"+id, nil)
	got["keep_days"] = 7
	upd := c.must(http.StatusOK, "PATCH", "/api/v1/timelapses/"+id, got)
	if upd["keep_days"].(float64) != 7 {
		t.Fatalf("update: %v", upd)
	}

	fr := c.must(http.StatusOK, "GET", "/api/v1/timelapses/"+id+"/frames", nil)
	if fr["count"].(float64) != 0 {
		t.Fatalf("frames: %v", fr)
	}
	// Images need the timelapse token.
	if code, _ := e.client().do("GET", "/api/v1/public/timelapses/"+id+"/frames/latest", nil); code != http.StatusUnauthorized {
		t.Errorf("image without token: %d", code)
	}
	if code, _ := e.client().do("GET", fmt.Sprintf("/api/v1/public/timelapses/%s/frames/latest?token=forged", id), nil); code != http.StatusUnauthorized {
		t.Errorf("forged token: %d", code)
	}
	// Exports need frames.
	if code, body := c.do("POST", "/api/v1/timelapses/"+id+"/exports", map[string]any{"format": "mp4"}); code != http.StatusUnprocessableEntity {
		t.Errorf("export with no frames: %d %v", code, body)
	}
	if code, _ := c.do("POST", "/api/v1/timelapses/"+id+"/exports", map[string]any{"format": "avi"}); code != http.StatusUnprocessableEntity {
		t.Errorf("bad format: %d", code)
	}
	list := c.must(http.StatusOK, "GET", "/api/v1/timelapses", nil)
	if n := len(list["data"].([]any)); n != 1 {
		t.Fatalf("list: %d", n)
	}
	// Deleting the route removes the timelapse.
	c.must(http.StatusNoContent, "DELETE", "/api/v1/routes/"+rt["id"].(string), nil)
	if code, _ := c.do("GET", "/api/v1/timelapses/"+id, nil); code != http.StatusNotFound {
		t.Errorf("after route delete: %d", code)
	}
}
