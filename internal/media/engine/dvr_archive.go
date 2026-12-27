package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/storage"
	"signalmedia.live/encoroute/internal/store"
)

// DVR archive (ARCHITECTURE §3.7). When an input has an archive target, segments that age out of
// its rolling window are not deleted: runs of up to ten minutes are hard-linked into a staging
// folder (/data/dvr-archive/{chunk}) and uploaded as one MPEG-TS object, the segments joined byte
// for byte. The chunk row keeps a byte index of its segments, so playback and clips read only the
// ranges they need. Nothing is encoded, and the window on disk stays the size it was set to.

const (
	archiveChunkDur   = 10 * time.Minute
	archiveChunkBytes = 512 << 20
	// MaxArchivePlaylist is the longest range one archive playlist covers.
	MaxArchivePlaylist = 12 * time.Hour
)

// archiveHeadLocked stages complete runs of expired segments as chunks and removes them from the
// window. A run is complete when it reaches ten minutes or 512 MiB, or when the next segment
// starts a new epoch. A shorter run waits for more expired segments, at most ten minutes.
func (d *dvrRun) archiveHeadLocked(cutoff int64, cfg *store.Input) (staged []*store.DVRChunk, drop []*dvrSeg) {
	for len(d.segs) > 1 && d.segs[0].end() < cutoff {
		head := d.segs[0]
		n, full := 0, false
		var dur, size int64
		for n < len(d.segs)-1 {
			s := d.segs[n]
			if n > 0 && (s.Epoch != head.Epoch || s.Seq != d.segs[n-1].Seq+1) {
				full = true
				break
			}
			if s.end() >= cutoff {
				break
			}
			if dur >= archiveChunkDur.Milliseconds() || size >= archiveChunkBytes {
				full = true
				break
			}
			dur, size, n = dur+s.Dur, size+s.Bytes, n+1
		}
		if !full && head.end() >= cutoff-archiveChunkDur.Milliseconds() {
			break // wait for the rest of the run
		}
		c, err := d.stageLocked(d.segs[:n], cfg)
		if err != nil {
			d.in.e.log.Warn("dvr archive: staging failed, the footage is dropped", "input", d.in.ID, "err", err)
			d.in.e.event("dvr.archive_failed", events.Warning, "input", d.in.ID, map[string]any{"error": err.Error()})
		} else {
			staged = append(staged, c)
		}
		drop = append(drop, d.popLocked(n)...)
	}
	return staged, drop
}

// stageLocked hard-links segments into a new chunk folder and builds the chunk's byte index.
func (d *dvrRun) stageLocked(segs []*dvrSeg, cfg *store.Input) (*store.DVRChunk, error) {
	e := d.in.e
	id := ids.New()
	dir := filepath.Join(e.cfg.DataDir, "dvr-archive", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var idx []store.DVRChunkSeg
	var off int64
	for _, s := range segs {
		dst := filepath.Join(dir, fmt.Sprintf("%06d.ts", len(idx)))
		if err := os.Link(d.file(s), dst); err != nil {
			if err := copyFile(d.file(s), dst); err != nil {
				continue // the segment is gone: leave it out
			}
		}
		size := s.Bytes
		if st, err := os.Stat(dst); err == nil {
			size = st.Size()
		}
		idx = append(idx, store.DVRChunkSeg{Start: s.Start, Dur: s.Dur, Offset: off, Bytes: size, Disc: s.Disc, Keys: s.Keys})
		off += size
	}
	if len(idx) == 0 {
		os.RemoveAll(dir)
		return nil, errors.New("no segment files to archive")
	}
	first, last := idx[0], idx[len(idx)-1]
	start := time.UnixMilli(first.Start).UTC()
	c := &store.DVRChunk{ID: id, InputID: d.in.ID, InputName: cfg.Name, StorageID: cfg.DVRArchiveStorageID, Status: "pending",
		LocalDir: dir, Epoch: segs[0].Epoch, StartAt: first.Start, EndAt: last.Start + last.Dur, Bytes: off, Segments: idx,
		ObjectKey: fmt.Sprintf("dvr-archive/%s/%s/%s_%s.ts", cfg.Slug, start.Format("2006-01-02"), start.Format("150405"), id)}
	if cfg.DVRArchiveKeepS > 0 {
		c.ExpiresAt = c.EndAt + int64(cfg.DVRArchiveKeepS)*1000
	}
	return c, nil
}

// queueChunk records a staged chunk and queues its upload.
func (e *Engine) queueChunk(c *store.DVRChunk) {
	if err := e.st.CreateDVRChunk(context.Background(), c); err != nil {
		e.log.Warn("dvr archive: save chunk", "input", c.InputID, "err", err)
		os.RemoveAll(c.LocalDir)
		return
	}
	e.queueUpload(c.StorageID, "dvr_chunk", c.ID, c.LocalDir, c.ObjectKey)
}

// stagedFiles lists a chunk's staged segment files in order, with their total size.
func stagedFiles(dir string) ([]string, int64, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0, err
	}
	var files []string
	var total int64
	for _, en := range ents {
		if en.IsDir() || !strings.HasSuffix(en.Name(), ".ts") {
			continue
		}
		info, err := en.Info()
		if err != nil {
			return nil, 0, err
		}
		files = append(files, filepath.Join(dir, en.Name()))
		total += info.Size()
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, 0, fmt.Errorf("%s has no staged segments", dir)
	}
	return files, total, nil
}

type multiCloser struct {
	io.Reader
	files []*os.File
}

func (m *multiCloser) Close() error {
	for _, f := range m.files {
		f.Close()
	}
	return nil
}

// stagedRange reads bytes [off, off+n) of the staged files as one stream.
func stagedRange(dir string, off, n int64) (io.ReadCloser, error) {
	files, _, err := stagedFiles(dir)
	if err != nil {
		return nil, err
	}
	m := &multiCloser{}
	var readers []io.Reader
	var pos int64
	for _, name := range files {
		st, err := os.Stat(name)
		if err != nil {
			m.Close()
			return nil, err
		}
		size := st.Size()
		if pos+size > off && pos < off+n {
			f, err := os.Open(name)
			if err != nil {
				m.Close()
				return nil, err
			}
			m.files = append(m.files, f)
			if off > pos {
				if _, err := f.Seek(off-pos, io.SeekStart); err != nil {
					m.Close()
					return nil, err
				}
			}
			readers = append(readers, f)
		}
		pos += size
	}
	m.Reader = io.LimitReader(io.MultiReader(readers...), n)
	return m, nil
}

// uploadChunk joins a chunk's staged segments into one object on the target.
func (e *Engine) uploadChunk(ctx context.Context, t *store.StorageTarget, j *store.UploadJob) error {
	_, total, err := stagedFiles(j.LocalPath)
	if err != nil {
		return err
	}
	r, err := stagedRange(j.LocalPath, 0, total)
	if err != nil {
		return err
	}
	defer r.Close()
	if t.Kind == "local" {
		dir, err := storage.LocalDir(e.cfg.StorageRoot, t.PathPrefix)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(j.ObjectKey))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return err
		}
		tmp := dst + ".part"
		out, err := os.Create(tmp)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, r); err != nil {
			out.Close()
			os.Remove(tmp)
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		return os.Rename(tmp, dst)
	}
	cfg, err := e.s3Config(t)
	if err != nil {
		return err
	}
	cl, err := storage.NewS3Client(cfg)
	if err != nil {
		return err
	}
	uctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	_, err = cl.PutObject(uctx, cfg.Bucket, objectKey(cfg.Prefix, j.ObjectKey), r, total,
		minio.PutObjectOptions{ContentType: "video/mp2t", PartSize: 64 << 20})
	return err
}

// chunkUploaded marks a chunk archived and frees its staging folder.
func (e *Engine) chunkUploaded(j *store.UploadJob) {
	ctx := context.Background()
	c, err := e.st.GetDVRChunk(ctx, j.SubjectID)
	if err != nil {
		os.RemoveAll(j.LocalPath) // the chunk expired or was deleted meanwhile
		return
	}
	os.RemoveAll(c.LocalDir)
	c.Status, c.StorageID, c.ObjectKey, c.LocalDir, c.Error = "archived", j.StorageID, j.ObjectKey, "", ""
	if err := e.st.UpdateDVRChunk(ctx, c); err != nil {
		e.log.Warn("dvr archive: update chunk", "chunk", c.ID, "err", err)
	}
}

// chunkUploadFailed keeps a chunk's staged footage after its upload gave up; the janitor retries.
func (e *Engine) chunkUploadFailed(j *store.UploadJob) {
	ctx := context.Background()
	c, err := e.st.GetDVRChunk(ctx, j.SubjectID)
	if err != nil {
		return
	}
	c.Status, c.Error = "failed", j.Error
	_ = e.st.UpdateDVRChunk(ctx, c)
}

// archiveJanitor deletes chunks past their retention and retries failed uploads every six hours.
func (e *Engine) archiveJanitor() {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	var lastRetry time.Time
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-t.C:
		}
		for {
			cs, err := e.st.ExpiredDVRChunks(e.ctx, time.Now().UnixMilli(), 200)
			if err != nil || len(cs) == 0 {
				break
			}
			for _, c := range cs {
				if err := e.DeleteDVRChunk(e.ctx, c); err != nil {
					e.log.Warn("dvr archive: delete expired chunk", "chunk", c.ID, "err", err)
				}
			}
			if len(cs) < 200 {
				break
			}
		}
		if time.Since(lastRetry) < 6*time.Hour {
			continue
		}
		lastRetry = time.Now()
		cs, _ := e.st.FailedDVRChunks(e.ctx)
		for _, c := range cs {
			if c.LocalDir == "" || c.StorageID == "" {
				continue
			}
			if _, err := os.Stat(c.LocalDir); err != nil {
				continue
			}
			c.Status, c.Error = "pending", ""
			if e.st.UpdateDVRChunk(e.ctx, c) == nil {
				e.queueUpload(c.StorageID, "dvr_chunk", c.ID, c.LocalDir, c.ObjectKey)
			}
		}
	}
}

// DeleteDVRChunk removes a chunk's object, its staged footage and its row. A row whose object
// cannot be removed (the target is unreachable) is kept so the deletion is retried.
func (e *Engine) DeleteDVRChunk(ctx context.Context, c *store.DVRChunk) error {
	if c.LocalDir != "" {
		os.RemoveAll(c.LocalDir)
	}
	if c.Status == "archived" && c.StorageID != "" {
		if err := e.removeObject(ctx, c.StorageID, c.ObjectKey); err != nil {
			return err
		}
	}
	return e.st.DeleteDVRChunk(ctx, c.ID)
}

func (e *Engine) removeObject(ctx context.Context, storageID, key string) error {
	t, err := e.st.GetStorageTarget(ctx, storageID)
	if err != nil {
		return nil // the target is gone, and its objects with it as far as Encoroute is concerned
	}
	if t.Kind == "local" {
		p, err := e.LocalObjectPath(ctx, storageID, key)
		if err != nil {
			return err
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	cfg, err := e.s3Config(t)
	if err != nil {
		return err
	}
	cl, err := storage.NewS3Client(cfg)
	if err != nil {
		return err
	}
	return cl.RemoveObject(ctx, cfg.Bucket, objectKey(cfg.Prefix, key), minio.RemoveObjectOptions{})
}

// chunkRange reads bytes [off, off+n) of a chunk: from its staging folder while it waits to
// upload, otherwise from the storage target (a ranged GET on S3).
func (e *Engine) chunkRange(ctx context.Context, c *store.DVRChunk, off, n int64) (io.ReadCloser, error) {
	if c.LocalDir != "" {
		if r, err := stagedRange(c.LocalDir, off, n); err == nil {
			return r, nil
		}
	}
	if c.Status != "archived" || c.StorageID == "" {
		return nil, fmt.Errorf("chunk %s is not available (%s)", c.ID, c.Status)
	}
	t, err := e.st.GetStorageTarget(ctx, c.StorageID)
	if err != nil {
		return nil, fmt.Errorf("the archive's storage target is gone: %w", err)
	}
	if t.Kind == "local" {
		p, err := e.LocalObjectPath(ctx, c.StorageID, c.ObjectKey)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
		return &multiCloser{Reader: io.LimitReader(f, n), files: []*os.File{f}}, nil
	}
	cfg, err := e.s3Config(t)
	if err != nil {
		return nil, err
	}
	cl, err := storage.NewS3Client(cfg)
	if err != nil {
		return nil, err
	}
	opts := minio.GetObjectOptions{}
	if err := opts.SetRange(off, off+n-1); err != nil {
		return nil, err
	}
	return cl.GetObject(ctx, cfg.Bucket, objectKey(cfg.Prefix, c.ObjectKey), opts)
}

// ── playback ────────────────────────────────────────────────────────────────

// serveArchive serves /hls/{input}/archive.m3u8?from=&to= (a VOD playlist of byte ranges) and
// /hls/{input}/archive/{chunk}.ts (ranged reads of a chunk, proxied from the storage target).
func (e *Engine) serveArchive(w http.ResponseWriter, r *http.Request, inputID, rest, token string) {
	ctx := r.Context()
	if rest == "archive.m3u8" {
		from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
		to, _ := strconv.ParseInt(r.URL.Query().Get("to"), 10, 64)
		if to <= from || time.Duration(to-from)*time.Millisecond > MaxArchivePlaylist {
			http.Error(w, "from and to (unix ms) must span up to 12 hours", http.StatusBadRequest)
			return
		}
		cs, err := e.st.DVRChunksBetween(ctx, inputID, from, to)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte(archivePlaylist(cs, from, to, token)))
		return
	}
	name, _ := strings.CutPrefix(rest, "archive/")
	id, ok := strings.CutSuffix(name, ".ts")
	c, err := e.st.GetDVRChunk(ctx, id)
	if !ok || err != nil || c.InputID != inputID {
		http.NotFound(w, r)
		return
	}
	off, n, partial, ok := parseRange(r.Header.Get("Range"), c.Bytes)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", c.Bytes))
		http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	body, err := e.chunkRange(ctx, c, off, n)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	if partial {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, off+n-1, c.Bytes))
		w.WriteHeader(http.StatusPartialContent)
	}
	if r.Method == http.MethodHead {
		return
	}
	io.Copy(w, body)
}

// parseRange reads a single "bytes=a-b" range. No header means the whole object.
func parseRange(h string, size int64) (off, n int64, partial, ok bool) {
	if h == "" {
		return 0, size, false, size > 0
	}
	spec, found := strings.CutPrefix(h, "bytes=")
	a, b, dash := strings.Cut(spec, "-")
	if !found || !dash || strings.Contains(spec, ",") {
		return 0, 0, false, false
	}
	if a == "" { // suffix: the last b bytes
		k, err := strconv.ParseInt(b, 10, 64)
		if err != nil || k <= 0 {
			return 0, 0, false, false
		}
		k = min(k, size)
		return size - k, k, true, true
	}
	start, err := strconv.ParseInt(a, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, false, false
	}
	end := size - 1
	if b != "" {
		if end, err = strconv.ParseInt(b, 10, 64); err != nil || end < start {
			return 0, 0, false, false
		}
		end = min(end, size-1)
	}
	return start, end - start + 1, true, true
}

func archivePlaylist(cs []*store.DVRChunk, from, to int64, token string) string {
	type entry struct {
		c    *store.DVRChunk
		s    store.DVRChunkSeg
		disc bool
	}
	var es []entry
	var prev *entry
	for _, c := range cs {
		for _, s := range c.Segments {
			if s.Start+s.Dur <= from || s.Start >= to {
				continue
			}
			en := entry{c: c, s: s}
			if prev != nil && (prev.c.Epoch != c.Epoch || s.Disc || s.Start-(prev.s.Start+prev.s.Dur) > 1500) {
				en.disc = true
			}
			es = append(es, en)
			prev = &es[len(es)-1]
		}
	}
	target := int64(2)
	for _, en := range es {
		target = max(target, int64(math.Ceil(float64(en.s.Dur)/1000)))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:4\n#EXT-X-TARGETDURATION:%d\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-MEDIA-SEQUENCE:0\n", target)
	q := "?token=" + token
	for _, en := range es {
		if en.disc {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n#EXTINF:%.3f,\n#EXT-X-BYTERANGE:%d@%d\narchive/%s.ts%s\n",
			time.UnixMilli(en.s.Start).UTC().Format("2006-01-02T15:04:05.000Z"), float64(en.s.Dur)/1000,
			en.s.Bytes, en.s.Offset, en.c.ID, q)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}
