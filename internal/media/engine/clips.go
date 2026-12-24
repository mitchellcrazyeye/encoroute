package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/storage"
	"signalmedia.live/encoroute/internal/store"
)

// ErrNoDVR is returned when a clip is requested from an input without a running DVR window.
var ErrNoDVR = errors.New("DVR is not enabled for this input")

// remux joins TS segments with ffmpeg without encoding (unless precise), optionally trimming.
// format: mp4 (progressive, moov first), fmp4 (fragmented) or mkv.
func (e *Engine) remux(segs []string, out, format string, ss, dur float64, precise ...bool) error {
	list := out + ".list.txt"
	var b strings.Builder
	for _, s := range segs {
		fmt.Fprintf(&b, "file '%s'\n", strings.ReplaceAll(s, "'", `'\''`))
	}
	if err := os.WriteFile(list, []byte(b.String()), 0o644); err != nil {
		return err
	}
	defer os.Remove(list)
	args := []string{"-hide_banner", "-loglevel", "error", "-y"}
	if ss > 0 {
		args = append(args, "-ss", strconv.FormatFloat(ss, 'f', 3, 64))
	}
	args = append(args, "-f", "concat", "-safe", "0", "-i", list)
	if dur > 0 {
		args = append(args, "-t", strconv.FormatFloat(dur, 'f', 3, 64))
	}
	args = append(args, "-map", "0:v?", "-map", "0:a?")
	enc := len(precise) > 0 && precise[0]
	if enc {
		args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "18", "-c:a", "aac", "-b:a", "192k")
	} else {
		args = append(args, "-c", "copy")
	}
	// MP4 needs AAC in its raw form; TS carries ADTS. The filter fails on other codecs, so the
	// remux is retried without it.
	bsf := !enc && format != "mkv"
	head := args
	switch format {
	case "mkv":
		args = append(args, "-f", "matroska")
	case "fmp4":
		args = append(args, "-movflags", "+frag_keyframe+empty_moov+default_base_moof", "-f", "mp4")
	default:
		args = append(args, "-movflags", "+faststart", "-f", "mp4")
	}
	tail := args[len(head):]
	tmp := out + ".part"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	run := func(withBSF bool) error {
		a := append([]string{}, head...)
		if withBSF {
			a = append(a, "-bsf:a", "aac_adtstoasc")
		}
		a = append(append(a, tail...), tmp)
		cmd := lowPriority(ctx, e.cfg.FFmpeg, a)
		stderr := &tailBuffer{max: 2048}
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("ffmpeg: %v: %s", err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}
	err := run(bsf)
	if err != nil && bsf {
		err = run(false)
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, out)
}

// ClipRequest is POST /api/v1/streams/{id}/clip.
type ClipRequest struct {
	Seconds     int    `json:"seconds"`
	EndOffset   int    `json:"end_offset"`
	Precise     bool   `json:"precise"`
	Destination string `json:"destination"` // local | s3 | both
	StorageID   string `json:"storage_id"`
	RequestedBy string `json:"-"`
}

// CreateClip validates a clip request and starts the job. It returns the pending clip row.
func (e *Engine) CreateClip(ctx context.Context, inputID string, req ClipRequest) (*store.Clip, error) {
	in := e.Input(inputID)
	if in == nil {
		return nil, ErrNotFound
	}
	in.mu.Lock()
	d := in.dvr
	enabled := in.cfg.DVREnabled
	in.mu.Unlock()
	if d == nil || !enabled {
		return nil, ErrNoDVR
	}
	to := time.Now().Add(-time.Duration(req.EndOffset) * time.Second).UnixMilli()
	from := to - int64(req.Seconds)*1000
	d.mu.Lock()
	var oldest int64
	if len(d.segs) > 0 {
		oldest = d.segs[0].Start
	}
	d.mu.Unlock()
	if oldest == 0 {
		return nil, fmt.Errorf("the DVR window is empty: the input has not been live since DVR was enabled")
	}
	if to < oldest {
		return nil, fmt.Errorf("the requested range ended before the DVR window starts (%ds ago)", int(time.Since(time.UnixMilli(oldest)).Seconds()))
	}
	storageID := ""
	if req.Destination != "local" {
		t, err := e.clipStorage(ctx, req.StorageID)
		if err != nil {
			return nil, err
		}
		storageID = t.ID
	}
	c := &store.Clip{ID: ids.New(), InputID: inputID, RequestedBy: req.RequestedBy, Seconds: req.Seconds,
		EndOffsetS: req.EndOffset, Precise: req.Precise, Destination: req.Destination, Status: "pending",
		StorageID: storageID, CreatedAt: time.Now().UnixMilli()}
	if err := e.st.CreateClip(ctx, c); err != nil {
		return nil, err
	}
	go e.runClip(c, d, from, to)
	return c, nil
}

// clipStorage resolves the storage target for clip uploads: the one given, else the default
// target, else the only S3 target.
func (e *Engine) clipStorage(ctx context.Context, id string) (*store.StorageTarget, error) {
	if id != "" {
		t, err := e.st.GetStorageTarget(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("storage target %s not found", id)
		}
		return t, nil
	}
	ts, err := e.st.ListStorageTargets(ctx)
	if err != nil {
		return nil, err
	}
	var s3 []*store.StorageTarget
	for _, t := range ts {
		if t.IsDefault {
			return t, nil
		}
		if t.Kind == "s3" {
			s3 = append(s3, t)
		}
	}
	if len(s3) == 1 {
		return s3[0], nil
	}
	return nil, fmt.Errorf("no storage target: create one under /storage-targets, mark it default or pass storage_id")
}

func (e *Engine) runClip(c *store.Clip, d *dvrRun, from, to int64) {
	ctx := context.Background()
	fail := func(err error) {
		c.Status, c.Error, c.CompletedAt = "failed", err.Error(), time.Now().UnixMilli()
		_ = e.st.UpdateClip(ctx, c)
		e.event("recording.clip_failed", events.Warning, "clip", c.ID, map[string]any{"input_id": c.InputID, "error": c.Error})
	}
	c.Status = "processing"
	_ = e.st.UpdateClip(ctx, c)
	segs, start, end, err := d.rangeSegments(ctx, from, to)
	if err != nil {
		fail(err)
		return
	}
	// Hold the segments with hard links so the ring cannot delete them mid-remux.
	dir := filepath.Join(e.cfg.DataDir, "clips")
	work := filepath.Join(dir, "tmp-"+c.ID)
	if err := os.MkdirAll(work, 0o755); err != nil {
		fail(err)
		return
	}
	defer os.RemoveAll(work)
	var files []string
	for _, s := range segs {
		dst := filepath.Join(work, strconv.Itoa(s.Seq)+".ts")
		if err := os.Link(d.file(s), dst); err != nil {
			if err := copyFile(d.file(s), dst); err != nil {
				fail(fmt.Errorf("segment %d is gone: %w", s.Seq, err))
				return
			}
		}
		files = append(files, dst)
	}
	if c.Precise {
		start = max(from, segs[0].Start)
	}
	ss := float64(start-segs[0].Start) / 1000
	dur := float64(end-start) / 1000
	out := filepath.Join(dir, c.ID+".mp4")
	if err := e.remux(files, out, "mp4", ss, dur, c.Precise); err != nil {
		fail(err)
		return
	}
	st, err := os.Stat(out)
	if err != nil {
		fail(err)
		return
	}
	c.Status, c.LocalPath, c.Bytes = "ready", out, st.Size()
	c.RangeStartAt, c.RangeEndAt, c.CompletedAt = start, end, time.Now().UnixMilli()
	if err := e.st.UpdateClip(ctx, c); err != nil {
		e.log.Warn("clip update", "err", err)
	}
	if c.Destination == "local" || c.StorageID == "" {
		e.clipReady(c)
		return
	}
	in := e.Input(c.InputID)
	slug := c.InputID
	if in != nil {
		slug = in.Config().Slug
	}
	key := fmt.Sprintf("clips/%s/%s_%s.mp4", slug, time.UnixMilli(start).UTC().Format("20060102-150405"), c.ID)
	e.queueUpload(c.StorageID, "clip", c.ID, out, key)
}

func (e *Engine) clipReady(c *store.Clip) {
	payload := map[string]any{"clip_id": c.ID, "input_id": c.InputID, "bytes": c.Bytes,
		"range_start_at": c.RangeStartAt, "range_end_at": c.RangeEndAt}
	if c.LocalPath != "" {
		payload["download_url"] = e.cfg.PublicURL + "/api/v1/clips/" + c.ID + "/download"
	}
	if c.ObjectKey != "" {
		payload["object_key"] = c.ObjectKey
		if u, err := e.ObjectURL(context.Background(), c.StorageID, c.ObjectKey, 24*time.Hour); err == nil && u != "" {
			payload["object_url"] = u
		}
	}
	e.event("recording.clip_ready", events.Info, "clip", c.ID, payload)
}

// ── uploads ─────────────────────────────────────────────────────────────────

func (e *Engine) queueUpload(storageID, subjectType, subjectID, local, key string) {
	j := &store.UploadJob{ID: ids.New(), StorageID: storageID, SubjectType: subjectType, SubjectID: subjectID,
		LocalPath: local, ObjectKey: key}
	if err := e.st.QueueUpload(context.Background(), j); err != nil {
		e.log.Warn("queue upload", "err", err)
		return
	}
	select {
	case e.uploadKick <- struct{}{}:
	default:
	}
}

// uploadLoop runs queued uploads with retries (multipart for large files, handled by the client).
func (e *Engine) uploadLoop() {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-t.C:
		case <-e.uploadKick:
		}
		jobs, err := e.st.NextUploads(e.ctx, 4)
		if err != nil {
			continue
		}
		for _, j := range jobs {
			e.runUpload(j)
		}
	}
}

func (e *Engine) runUpload(j *store.UploadJob) {
	ctx := e.ctx
	j.Status, j.Attempts = "uploading", j.Attempts+1
	_ = e.st.UpdateUpload(ctx, j)
	err := e.upload(ctx, j)
	if err == nil {
		j.Status, j.Error = "done", ""
		_ = e.st.UpdateUpload(ctx, j)
		e.uploaded(j)
		return
	}
	j.Error = err.Error()
	if j.Attempts >= 10 {
		j.Status = "failed"
		e.event("upload.failed", events.Critical, j.SubjectType, j.SubjectID, map[string]any{"error": j.Error, "object_key": j.ObjectKey})
	} else {
		j.Status = "queued"
		backoff := time.Duration(min(1<<j.Attempts, 360)) * 10 * time.Second
		j.NextAttemptAt = time.Now().Add(backoff).UnixMilli()
	}
	e.log.Warn("upload failed", "object", j.ObjectKey, "attempt", j.Attempts, "err", err)
	_ = e.st.UpdateUpload(ctx, j)
}

func (e *Engine) s3Config(t *store.StorageTarget) (storage.S3Config, error) {
	ak, err1 := e.box.OpenString(t.AccessKeyEnc, storage.AccessKeyAAD(t.ID))
	sk, err2 := e.box.OpenString(t.SecretKeyEnc, storage.SecretKeyAAD(t.ID))
	if err := errors.Join(err1, err2); err != nil {
		return storage.S3Config{}, fmt.Errorf("cannot decrypt storage credentials: %w", err)
	}
	return storage.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, Prefix: t.PathPrefix,
		AccessKey: ak, SecretKey: sk, PathStyle: t.ForcePathStyle}, nil
}

func (e *Engine) upload(ctx context.Context, j *store.UploadJob) error {
	t, err := e.st.GetStorageTarget(ctx, j.StorageID)
	if err != nil {
		return fmt.Errorf("storage target: %w", err)
	}
	if t.Kind == "local" {
		dir, err := storage.LocalDir(e.cfg.StorageRoot, t.PathPrefix)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(j.ObjectKey))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return err
		}
		return copyStream(j.LocalPath, dst)
	}
	cfg, err := e.s3Config(t)
	if err != nil {
		return err
	}
	cl, err := storage.NewS3Client(cfg)
	if err != nil {
		return err
	}
	ct := mime.TypeByExtension(filepath.Ext(j.LocalPath))
	if ct == "" {
		ct = "application/octet-stream"
	}
	uctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	_, err = cl.FPutObject(uctx, cfg.Bucket, objectKey(cfg.Prefix, j.ObjectKey), j.LocalPath, minio.PutObjectOptions{ContentType: ct})
	return err
}

func objectKey(prefix, key string) string {
	if prefix = strings.Trim(prefix, "/"); prefix != "" {
		return prefix + "/" + key
	}
	return key
}

func copyStream(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// uploaded updates the subject of a finished upload.
func (e *Engine) uploaded(j *store.UploadJob) {
	ctx := context.Background()
	switch j.SubjectType {
	case "clip":
		c, err := e.st.GetClip(ctx, j.SubjectID)
		if err != nil {
			return
		}
		c.StorageID, c.ObjectKey = j.StorageID, j.ObjectKey
		if c.Destination == "s3" && c.LocalPath != "" {
			os.Remove(c.LocalPath)
			c.LocalPath = ""
		}
		_ = e.st.UpdateClip(ctx, c)
		e.clipReady(c)
	case "timelapse_export":
		e.exportUploaded(j)
	case "recording_file":
		drop := false
		if rec, err := e.recordingOfFile(ctx, j.SubjectID); err == nil && rec.InputID != "" {
			if in := e.Input(rec.InputID); in != nil {
				drop = in.Config().RecordDeleteLocal
			}
		}
		_ = e.st.SetRecordingFileRemote(ctx, j.SubjectID, j.StorageID, j.ObjectKey, drop)
		if drop {
			os.Remove(j.LocalPath)
		}
		e.event("recording.uploaded", events.Info, "recording_file", j.SubjectID, map[string]any{"object_key": j.ObjectKey})
	}
}

func (e *Engine) recordingOfFile(ctx context.Context, fileID string) (*store.Recording, error) {
	var recID string
	if err := e.st.DB.QueryRowContext(ctx, `SELECT recording_id FROM recording_files WHERE id = ?`, fileID).Scan(&recID); err != nil {
		return nil, err
	}
	return e.st.GetRecording(ctx, recID)
}

// ObjectURL returns a URL for an uploaded object: the target's public base URL if set, otherwise
// a presigned URL valid for ttl. Local targets have no URL (download through the API).
func (e *Engine) ObjectURL(ctx context.Context, storageID, key string, ttl time.Duration) (string, error) {
	t, err := e.st.GetStorageTarget(ctx, storageID)
	if err != nil {
		return "", err
	}
	if t.Kind != "s3" {
		return "", nil
	}
	cfg, err := e.s3Config(t)
	if err != nil {
		return "", err
	}
	full := objectKey(cfg.Prefix, key)
	if t.PublicBaseURL != "" {
		return strings.TrimRight(t.PublicBaseURL, "/") + "/" + full, nil
	}
	cl, err := storage.NewS3Client(cfg)
	if err != nil {
		return "", err
	}
	u, err := cl.PresignedGetObject(ctx, cfg.Bucket, full, ttl, nil)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// LocalObjectPath is where a local storage target keeps an uploaded object.
func (e *Engine) LocalObjectPath(ctx context.Context, storageID, key string) (string, error) {
	t, err := e.st.GetStorageTarget(ctx, storageID)
	if err != nil {
		return "", err
	}
	if t.Kind != "local" {
		return "", errors.New("not a local target")
	}
	dir, err := storage.LocalDir(e.cfg.StorageRoot, t.PathPrefix)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.FromSlash(key)), nil
}
