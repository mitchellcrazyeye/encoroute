package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestStorageUsage(t *testing.T) {
	e := newEnv(t)
	c := e.owner()
	write := func(rel string, n int) {
		p := filepath.Join(e.dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, n), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write("recordings/r1/a.mp4", 1000)
	write("recordings/r1/b.mp4", 500)
	write("media/song.m4a", 300)
	write("storage/archive/clips/c.mp4", 200)
	write("storage/archive/recordings/r.mp4", 100)
	c.must(http.StatusCreated, "POST", "/api/v1/storage-targets", map[string]any{"name": "Archive", "kind": "local", "path_prefix": "archive/"})

	u := c.must(http.StatusOK, "GET", "/api/v1/storage/usage?refresh=1", nil)
	cats := map[string]map[string]any{}
	for _, x := range u["local"].(map[string]any)["categories"].([]any) {
		m := x.(map[string]any)
		cats[m["key"].(string)] = m
	}
	if cats["recordings"]["bytes"].(float64) != 1500 || cats["recordings"]["files"].(float64) != 2 {
		t.Errorf("recordings: %v", cats["recordings"])
	}
	if cats["media"]["bytes"].(float64) != 300 || cats["storage"]["bytes"].(float64) != 300 {
		t.Errorf("media %v, storage %v", cats["media"], cats["storage"])
	}
	if cats["other"]["bytes"].(float64) <= 0 { // the test database is named test.db, so it lands here
		t.Errorf("other: %v", cats["other"])
	}
	if d, ok := u["disk"].(map[string]any); !ok || d["total"].(float64) <= 0 || d["free"].(float64) <= 0 {
		t.Errorf("disk: %v", u["disk"])
	}
	tg := u["targets"].([]any)
	if len(tg) != 1 {
		t.Fatalf("targets: %v", tg)
	}
	a := tg[0].(map[string]any)
	if a["bytes"].(float64) != 300 || a["objects"].(float64) != 2 || len(a["groups"].([]any)) != 2 {
		t.Errorf("archive: %v", a)
	}

	// Cached for a while unless refreshed.
	write("media/two.m4a", 50)
	u = c.must(http.StatusOK, "GET", "/api/v1/storage/usage", nil)
	before := u["local"].(map[string]any)["bytes"].(float64)
	u = c.must(http.StatusOK, "GET", "/api/v1/storage/usage?refresh=1", nil)
	if after := u["local"].(map[string]any)["bytes"].(float64); after != before+50 {
		t.Errorf("refresh: %v then %v", before, after)
	}
}
