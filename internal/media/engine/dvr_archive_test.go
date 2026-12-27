package engine

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/secrets"
	"signalmedia.live/encoroute/internal/store"
	"signalmedia.live/encoroute/internal/ws"
)

func segBody(seq int) []byte {
	return bytes.Repeat([]byte(fmt.Sprintf("<%05d>", seq)), 20+seq%7) // distinct, uneven sizes
}

// TestDVRArchive runs footage that ages out of the window through staging, upload to a local
// target, playback by byte range, clipping and retention.
func TestDVRArchive(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(ctx, filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	box, _ := secrets.New(bytes.Repeat([]byte{7}, 32))
	e := New(Config{DataDir: filepath.Join(dir, "data"), StorageRoot: filepath.Join(dir, "storage")}, st, box,
		events.NewBus(st, log), ws.NewHub(log), log)
	e.ctx, e.cancel = context.WithCancel(ctx)
	defer e.cancel()
	target := &store.StorageTarget{ID: "tgt1", Name: "Archive", Kind: "local", PathPrefix: "archive"}
	if err := st.SaveStorageTarget(ctx, target, true); err != nil {
		t.Fatal(err)
	}

	cfg := &store.Input{ID: "in1", Name: "Cam", Slug: "cam", DVREnabled: true, DVRWindowS: 3600,
		DVRArchiveStorageID: "tgt1", DVRArchiveKeepS: 4 * 24 * 3600}
	in := &Input{ID: "in1", e: e, cfg: cfg}
	d := &dvrRun{in: in, dir: filepath.Join(e.cfg.DataDir, "dvr", "in1"), recs: map[string]*recRun{}, added: make(chan struct{})}
	// Epoch A: 400 two-second segments three hours ago (expired). Epoch B: 5 live ones.
	now := time.Now().UnixMilli()
	base := now - 3*3600*1000
	var want []byte // epoch A as one stream
	add := func(seq int, epoch string, start int64) {
		s := &dvrSeg{Seq: seq, Epoch: epoch, Start: start, Dur: 2000, Keys: []int64{0}, Disc: seq == 0 || seq == 1000}
		os.MkdirAll(filepath.Join(d.dir, epoch), 0o755)
		body := segBody(seq)
		if err := os.WriteFile(d.file(s), body, 0o644); err != nil {
			t.Fatal(err)
		}
		if epoch == "a" {
			want = append(want, body...)
		}
		s.Bytes = int64(len(body))
		d.segs = append(d.segs, s)
		d.bytes += s.Bytes
	}
	for i := 0; i < 400; i++ {
		add(i, "a", base+int64(i)*2000)
	}
	for i := 0; i < 5; i++ {
		add(1000+i, "b", now-10_000+int64(i)*2000)
	}

	cutoff := now - 3600*1000
	d.mu.Lock()
	staged, drop := d.archiveHeadLocked(cutoff, cfg)
	d.mu.Unlock()
	if len(staged) != 2 || len(drop) != 400 || len(d.segs) != 5 {
		t.Fatalf("staged %d chunks, dropped %d, kept %d; want 2, 400, 5", len(staged), len(drop), len(d.segs))
	}
	if n := len(staged[0].Segments); n != 300 {
		t.Fatalf("first chunk holds %d segments, want 300 (ten minutes)", n)
	}
	for _, s := range drop {
		os.Remove(d.file(s)) // what the sweeper does: the staged hard links keep the data
	}
	for _, c := range staged {
		if c.ExpiresAt != c.EndAt+4*24*3600*1000 {
			t.Fatalf("expiry %d, want end + 4 days", c.ExpiresAt)
		}
		e.queueChunk(c)
	}

	// While staged, a chunk is readable from this server.
	c0, _ := st.GetDVRChunk(ctx, staged[0].ID)
	if c0.Status != "pending" {
		t.Fatalf("status %s before upload", c0.Status)
	}
	got := readRange(t, e, c0, c0.Segments[5].Offset, c0.Segments[5].Bytes)
	if !bytes.Equal(got, segBody(5)) {
		t.Fatal("staged range read returned the wrong bytes")
	}

	jobs, err := st.NextUploads(ctx, 10)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("%d upload jobs (%v), want 2", len(jobs), err)
	}
	for _, j := range jobs {
		e.runUpload(j)
	}
	var stored []byte
	for _, s := range staged {
		c, _ := st.GetDVRChunk(ctx, s.ID)
		if c.Status != "archived" || c.LocalDir != "" {
			t.Fatalf("chunk %s: status %s, local %q after upload", c.ID, c.Status, c.LocalDir)
		}
		if _, err := os.Stat(s.LocalDir); !os.IsNotExist(err) {
			t.Fatal("staging folder left behind")
		}
		p, _ := e.LocalObjectPath(ctx, "tgt1", c.ObjectKey)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, b...)
	}
	if !bytes.Equal(stored, want) {
		t.Fatal("archived objects are not the segments joined byte for byte")
	}

	// Playback: a VOD playlist of byte ranges.
	cs, _ := st.DVRChunksBetween(ctx, "in1", base, base+800_000)
	pl := archivePlaylist(cs, base, base+800_000, "tok")
	if n := strings.Count(pl, "#EXTINF"); n != 400 || !strings.Contains(pl, "#EXT-X-BYTERANGE:") || !strings.HasSuffix(pl, "#EXT-X-ENDLIST\n") {
		t.Fatalf("playlist has %d segments:\n%.400s", n, pl)
	}
	c1, _ := st.GetDVRChunk(ctx, staged[1].ID)
	seg := c1.Segments[3]
	if got := readRange(t, e, c1, seg.Offset, seg.Bytes); !bytes.Equal(got, segBody(303)) {
		t.Fatal("archived range read returned the wrong bytes")
	}

	// A clip across the two chunks reads one range from each.
	from, to := base+590_000, base+610_000
	ps, start, end, err := e.clipPieces(ctx, "in1", d, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 10 || start != base+590_000 || end != to {
		t.Fatalf("%d pieces %d–%d", len(ps), start, end)
	}
	work := t.TempDir()
	files, err := e.materialise(ctx, d, ps, work)
	if err != nil || len(files) != 2 {
		t.Fatalf("materialised %d files (%v), want 2", len(files), err)
	}
	var clip []byte
	for _, f := range files {
		b, _ := os.ReadFile(f)
		clip = append(clip, b...)
	}
	var wantClip []byte
	for i := 295; i < 305; i++ {
		wantClip = append(wantClip, segBody(i)...)
	}
	if !bytes.Equal(clip, wantClip) {
		t.Fatal("clip pieces hold the wrong bytes")
	}

	// Retention: shorten it and the janitor's query finds both chunks; deleting removes the objects.
	if err := st.SetDVRArchiveRetention(ctx, "in1", 3600); err != nil {
		t.Fatal(err)
	}
	exp, _ := st.ExpiredDVRChunks(ctx, time.Now().UnixMilli(), 10)
	if len(exp) != 2 {
		t.Fatalf("%d expired chunks, want 2", len(exp))
	}
	for _, c := range exp {
		if err := e.DeleteDVRChunk(ctx, c); err != nil {
			t.Fatal(err)
		}
		p, _ := e.LocalObjectPath(ctx, "tgt1", c.ObjectKey)
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatal("expired object still on the target")
		}
	}
	if sum, _ := st.DVRArchiveSummary(ctx, "in1", 5000); sum.Chunks != 0 {
		t.Fatalf("%d chunks left", sum.Chunks)
	}
}

func readRange(t *testing.T, e *Engine, c *store.DVRChunk, off, n int64) []byte {
	t.Helper()
	r, err := e.chunkRange(context.Background(), c, off, n)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseRange(t *testing.T) {
	for _, c := range []struct {
		h           string
		off, n      int64
		partial, ok bool
	}{
		{"", 0, 100, false, true},
		{"bytes=10-19", 10, 10, true, true},
		{"bytes=90-", 90, 10, true, true},
		{"bytes=-5", 95, 5, true, true},
		{"bytes=95-500", 95, 5, true, true},
		{"bytes=100-", 0, 0, false, false},
		{"bytes=1-2,4-5", 0, 0, false, false},
	} {
		off, n, partial, ok := parseRange(c.h, 100)
		if off != c.off || n != c.n || partial != c.partial || ok != c.ok {
			t.Errorf("%q: got %d %d %v %v", c.h, off, n, partial, ok)
		}
	}
}
