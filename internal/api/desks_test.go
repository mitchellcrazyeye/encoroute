package api_test

import (
	"net/http"
	"testing"
)

func TestClipDesks(t *testing.T) {
	e := newEnv(t)
	c := e.owner()
	cam := c.must(http.StatusCreated, "POST", "/api/v1/inputs", map[string]any{"name": "Cam", "mode": "push", "protocol": "rtmp"})
	id := cam["id"].(string)
	if code, _ := c.do("POST", "/api/v1/inputs/"+id+"/desks", map[string]any{"name": "Social"}); code != http.StatusConflict {
		t.Fatalf("a desk needs the DVR buffer: %d", code)
	}
	c.must(http.StatusOK, "PATCH", "/api/v1/inputs/"+id, map[string]any{"dvr_enabled": true})
	if code, _ := c.do("POST", "/api/v1/inputs/"+id+"/desks", map[string]any{"name": "Social", "max_clip_s": 2}); code != http.StatusUnprocessableEntity {
		t.Fatalf("max_clip_s below 5: %d", code)
	}
	d := c.must(http.StatusCreated, "POST", "/api/v1/inputs/"+id+"/desks", map[string]any{"name": "Social", "expires_in_s": 86400})
	if d["max_clip_s"].(float64) != 180 || d["expires_at"].(float64) <= 0 || d["key_hash"] != nil || d["key_enc"] != nil {
		t.Fatalf("desk: %v", d)
	}
	l := c.must(http.StatusOK, "GET", "/api/v1/inputs/"+id+"/desks", nil)
	if n := len(l["data"].([]any)); n != 1 {
		t.Fatalf("%d desks", n)
	}
	// No login on the public side, but the key must be right (and these tests run without an engine).
	anon := e.client()
	if code, _ := anon.do("GET", "/api/v1/public/desks/not-a-key", nil); code != http.StatusNotFound {
		t.Fatalf("bad key: %d", code)
	}
	c.must(http.StatusNoContent, "DELETE", "/api/v1/desks/"+d["id"].(string), nil)
	if l := c.must(http.StatusOK, "GET", "/api/v1/inputs/"+id+"/desks", nil); len(l["data"].([]any)) != 0 {
		t.Fatal("desk not revoked")
	}
}
