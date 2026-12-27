package api_test

import (
	"net/http"
	"testing"
	"time"
)

func TestDVRArchiveSettings(t *testing.T) {
	e := newEnv(t)
	c := e.owner()
	tg := c.must(http.StatusCreated, "POST", "/api/v1/storage-targets", map[string]any{"name": "Archive", "kind": "local", "path_prefix": "archive/"})
	cam := c.must(http.StatusCreated, "POST", "/api/v1/inputs", map[string]any{"name": "Cam", "mode": "push", "protocol": "rtmp"})
	id := cam["id"].(string)

	// Retention must outlast the window.
	if code, _ := c.do("PATCH", "/api/v1/inputs/"+id, map[string]any{"dvr_enabled": true, "dvr_window_s": 3 * 3600,
		"dvr_archive_storage_id": tg["id"], "dvr_archive_keep_s": 3600}); code != http.StatusUnprocessableEntity {
		t.Fatalf("keep shorter than the window: %d", code)
	}
	if code, _ := c.do("PATCH", "/api/v1/inputs/"+id, map[string]any{"dvr_archive_storage_id": "nope"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown target: %d", code)
	}
	in := c.must(http.StatusOK, "PATCH", "/api/v1/inputs/"+id, map[string]any{"dvr_enabled": true, "dvr_window_s": 3 * 3600,
		"dvr_archive_storage_id": tg["id"], "dvr_archive_keep_s": 4 * 24 * 3600})
	if in["dvr_archive_storage_id"] != tg["id"] || in["dvr_archive_keep_s"].(float64) != 4*24*3600 {
		t.Fatalf("settings not saved: %v", in)
	}

	a := c.must(http.StatusOK, "GET", "/api/v1/inputs/"+id+"/dvr/archive", nil)
	if a["storage_name"] != "Archive" || a["keep_s"].(float64) != 4*24*3600 || len(a["archive"].(map[string]any)["spans"].([]any)) != 0 {
		t.Fatalf("archive: %v", a)
	}

	// Absolute clip ranges are checked before they reach the engine (which these tests run without).
	end := time.Now().Add(-48 * time.Hour).UnixMilli()
	if code, _ := c.do("POST", "/api/v1/inputs/"+id+"/clip", map[string]any{"start_at": end - 2*3600_000, "end_at": end}); code != http.StatusUnprocessableEntity {
		t.Fatalf("clip over an hour: %d", code)
	}
	c.must(http.StatusOK, "DELETE", "/api/v1/inputs/"+id+"/dvr/archive", nil)
}
