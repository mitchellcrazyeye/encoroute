package api_test

import (
	"context"
	"net/http"
	"testing"

	"signalmedia.live/encoroute/internal/store"
)

func TestFileInputsAndRouteAudio(t *testing.T) {
	e := newEnv(t)
	c := e.owner()
	ctx := context.Background()
	for _, m := range []*store.MediaItem{
		{ID: "song", Name: "Song", Kind: "audio", Status: "ready", OriginalName: "song.mp3", Level: "original", DurationMS: 180000},
		{ID: "bad", Name: "Broken", Kind: "video", Status: "failed", OriginalName: "x.mov", Level: "original"},
	} {
		if err := e.st.SaveMedia(ctx, m, true); err != nil {
			t.Fatal(err)
		}
	}

	// Playlist validation.
	for _, opts := range []any{nil, map[string]any{"items": []string{}}, map[string]any{"items": []string{"nope"}},
		map[string]any{"items": []string{"bad"}}, map[string]any{"items": []string{"song"}, "start": "later"}} {
		if code, body := c.do("POST", "/api/v1/inputs", map[string]any{"name": "Music", "mode": "file", "media_options": opts}); code != http.StatusUnprocessableEntity {
			t.Errorf("%v: got %d %v", opts, code, body)
		}
	}
	music := c.must(http.StatusCreated, "POST", "/api/v1/inputs", map[string]any{"name": "Music", "mode": "file",
		"media_options": map[string]any{"items": []string{"song"}, "start": "live", "at_end": "loop", "shuffle": true}})
	if music["protocol"] != "file" {
		t.Fatalf("protocol: %v", music["protocol"])
	}

	// The library lists where an item is used and refuses to delete it while it is.
	lib := c.must(http.StatusOK, "GET", "/api/v1/media", nil)
	items := lib["data"].([]any)
	if len(items) != 2 {
		t.Fatalf("library: %v", lib)
	}
	for _, it := range items {
		m := it.(map[string]any)
		if m["id"] == "song" && len(m["used_by"].([]any)) != 1 {
			t.Errorf("used_by: %v", m["used_by"])
		}
	}
	c.must(http.StatusConflict, "DELETE", "/api/v1/media/song", nil)
	c.must(http.StatusNoContent, "DELETE", "/api/v1/media/bad", nil)
	c.must(http.StatusOK, "PATCH", "/api/v1/media/song", map[string]any{"name": "Theme"})
	c.must(http.StatusUnprocessableEntity, "PATCH", "/api/v1/media/song", map[string]any{"name": " "})
	c.must(http.StatusUnprocessableEntity, "POST", "/api/v1/inputs/"+music["id"].(string)+"/playlist", map[string]any{"command": "skip"})
	cam := c.must(http.StatusCreated, "POST", "/api/v1/inputs", map[string]any{"name": "Cam", "mode": "push", "protocol": "rtmp"})
	c.must(http.StatusConflict, "POST", "/api/v1/inputs/"+cam["id"].(string)+"/playlist", map[string]any{"command": "next"})

	// A route can take its audio from the music input.
	rt := c.must(http.StatusCreated, "POST", "/api/v1/routes", map[string]any{"input_id": cam["id"], "audio_input_id": music["id"]})
	if rt["audio_input_id"] != music["id"] || rt["audio_mode"] != "replace" {
		t.Fatalf("route audio: %v", rt)
	}
	for _, bad := range []map[string]any{{"audio_input_id": cam["id"]}, {"audio_input_id": "nope"}, {"audio_mode": "mix"}} {
		if code, body := c.do("PATCH", "/api/v1/routes/"+rt["id"].(string), bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%v: got %d %v", bad, code, body)
		}
	}
	rt = c.must(http.StatusOK, "PATCH", "/api/v1/routes/"+rt["id"].(string), map[string]any{"audio_mode": "add"})
	if rt["audio_mode"] != "add" {
		t.Fatalf("audio_mode: %v", rt)
	}
	// Deleting the music input leaves the route, with its own audio again; the playlist's file can go too.
	c.must(http.StatusNoContent, "DELETE", "/api/v1/inputs/"+music["id"].(string), nil)
	rt = c.must(http.StatusOK, "GET", "/api/v1/routes/"+rt["id"].(string), nil)
	if v, ok := rt["audio_input_id"]; ok && v != "" {
		t.Fatalf("audio_input_id kept after delete: %v", v)
	}
	c.must(http.StatusNoContent, "DELETE", "/api/v1/media/song", nil)
}
