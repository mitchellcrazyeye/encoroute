package engine

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/store"
)

// ExportRequest says how to turn a range of frames into a video. Exports are the only place a
// timelapse encodes video; they run one at a time at low priority so live streams are not slowed.
type ExportRequest struct {
	From        int64   `json:"from,omitempty"` // unix ms; 0 = first frame
	To          int64   `json:"to,omitempty"`   // unix ms; 0 = last frame
	Format      string  `json:"format"`         // mp4 | webm | gif | zip
	FPS         float64 `json:"fps,omitempty"`  // playback frame rate (default 30)
	DurationS   float64 `json:"duration_s,omitempty"`
	Step        int     `json:"step,omitempty"`  // use every Nth frame (default 1)
	Width       int     `json:"width,omitempty"` // 0 = frame width (GIF: at most 640)
	Quality     string  `json:"quality,omitempty"`
	Deflicker   bool    `json:"deflicker,omitempty"`
	Destination string  `json:"destination,omitempty"` // local | s3 | both
	StorageID   string  `json:"storage_id,omitempty"`
}

// Plan works out the frames and frame rate an export uses. With duration_s set, the frame rate is
// chosen to fit (up to 60 fps, then frames are skipped).
func (r *ExportRequest) Plan(n int) (frames int, fps float64) {
	step := max(r.Step, 1)
	frames = (n + step - 1) / step
	fps = r.FPS
	if fps <= 0 {
		fps = 30
	}
	if r.DurationS > 0 && frames > 0 {
		fps = float64(frames) / r.DurationS
		if fps > 60 {
			extra := int(math.Ceil(fps / 60))
			r.Step = step * extra
			frames = (n + r.Step - 1) / r.Step
			fps = math.Min(60, float64(frames)/r.DurationS)
		}
		fps = math.Max(fps, 0.5)
	}
	if r.Step == 0 {
		r.Step = step
	}
	return frames, math.Round(fps*1000) / 1000
}

// Normalize validates and fills defaults.
func (r *ExportRequest) Normalize() error {
	switch r.Format {
	case "":
		r.Format = "mp4"
	case "mp4", "webm", "gif", "zip":
	default:
		return errors.New("format must be mp4, webm, gif or zip")
	}
	if r.FPS < 0 || r.FPS > 120 {
		return errors.New("fps must be 1–120")
	}
	if r.DurationS < 0 || r.DurationS > 3600 {
		return errors.New("duration_s must be up to 3600")
	}
	if r.Step < 0 || r.Step > 10000 {
		return errors.New("step must be 1–10000")
	}
	if r.Width != 0 && (r.Width < 64 || r.Width > 7680) {
		return errors.New("width must be 64–7680, or 0 for the frame width")
	}
	switch r.Quality {
	case "":
		r.Quality = "high"
	case "high", "medium", "small":
	default:
		return errors.New("quality must be high, medium or small")
	}
	switch r.Destination {
	case "":
		r.Destination = "local"
	case "local":
	case "s3", "both":
		if r.StorageID == "" {
			return errors.New("storage_id is required to upload")
		}
	default:
		return errors.New("destination must be local, s3 or both")
	}
	if r.From != 0 && r.To != 0 && r.To < r.From {
		return errors.New("to must be after from")
	}
	return nil
}

// CreateTimelapseExport queues an export of a timelapse's frames.
func (e *Engine) CreateTimelapseExport(ctx context.Context, tl *store.Timelapse, req ExportRequest) (*store.TimelapseExport, error) {
	if err := req.Normalize(); err != nil {
		return nil, err
	}
	frames, err := e.st.ListTimelapseFrames(ctx, tl.ID, req.From, req.To, 0)
	if err != nil {
		return nil, err
	}
	if len(frames) == 0 {
		return nil, errors.New("no frames in that range")
	}
	n, fps := req.Plan(len(frames))
	if req.Format != "zip" && n < 2 {
		return nil, errors.New("a video needs at least 2 frames")
	}
	req.FPS = fps
	settings, _ := json.Marshal(req)
	x := &store.TimelapseExport{ID: ids.New(), TimelapseID: tl.ID, Settings: settings, Status: "pending", Frames: n,
		CreatedAt: store.NowMS()}
	if req.Format != "zip" {
		x.DurationS = math.Round(float64(n)/fps*10) / 10
	}
	if err := e.st.CreateTimelapseExport(ctx, x); err != nil {
		return nil, err
	}
	go e.runExport(tl, x, req, frames)
	return x, nil
}

func (e *Engine) runExport(tl *store.Timelapse, x *store.TimelapseExport, req ExportRequest, all []*store.TimelapseFrame) {
	select {
	case e.exportSem <- struct{}{}:
	case <-e.ctx.Done():
		return
	}
	defer func() { <-e.exportSem }()
	ctx := e.ctx
	x.Status = "processing"
	_ = e.st.UpdateTimelapseExport(ctx, x)
	var frames []*store.TimelapseFrame
	for i := 0; i < len(all); i += req.Step {
		frames = append(frames, all[i])
	}
	dir := filepath.Join(e.cfg.DataDir, "timelapse-exports")
	_ = os.MkdirAll(dir, 0o755)
	ext := req.Format
	out := filepath.Join(dir, x.ID+"."+ext)
	var err error
	if req.Format == "zip" {
		err = e.zipFrames(ctx, tl, x, frames, out)
	} else {
		err = e.encodeFrames(ctx, tl, x, req, frames, out)
	}
	if err != nil {
		os.Remove(out)
		x.Status, x.Error, x.CompletedAt = "failed", err.Error(), store.NowMS()
		_ = e.st.UpdateTimelapseExport(context.Background(), x)
		e.log.Warn("timelapse export failed", "timelapse", tl.Name, "err", err)
		return
	}
	fi, _ := os.Stat(out)
	x.Status, x.Progress, x.LocalPath, x.CompletedAt = "ready", 1, out, store.NowMS()
	if fi != nil {
		x.Bytes = fi.Size()
	}
	_ = e.st.UpdateTimelapseExport(context.Background(), x)
	if req.Destination != "local" {
		key := "timelapses/" + slugify(tl.Name) + "/" + time.Now().UTC().Format("20060102-150405") + "_" + x.ID + "." + ext
		e.queueUpload(req.StorageID, "timelapse_export", x.ID, out, key)
		return
	}
	e.exportReady(x)
}

func (e *Engine) exportReady(x *store.TimelapseExport) {
	payload := map[string]any{"export_id": x.ID, "timelapse_id": x.TimelapseID, "bytes": x.Bytes, "frames": x.Frames,
		"duration_s": x.DurationS}
	if x.LocalPath != "" {
		payload["download_url"] = e.cfg.PublicURL + "/api/v1/timelapse-exports/" + x.ID + "/download"
	}
	if x.ObjectKey != "" {
		payload["object_key"] = x.ObjectKey
	}
	e.event("timelapse.export_ready", events.Info, "timelapse_export", x.ID, payload)
}

// exportUploaded records where an export went once its upload finishes.
func (e *Engine) exportUploaded(j *store.UploadJob) {
	ctx := context.Background()
	x, err := e.st.GetTimelapseExport(ctx, j.SubjectID)
	if err != nil {
		return
	}
	x.StorageID, x.ObjectKey = j.StorageID, j.ObjectKey
	var req ExportRequest
	_ = json.Unmarshal(x.Settings, &req)
	if req.Destination == "s3" && x.LocalPath != "" {
		os.Remove(x.LocalPath)
		x.LocalPath = ""
	}
	_ = e.st.UpdateTimelapseExport(ctx, x)
	e.exportReady(x)
}

func (e *Engine) zipFrames(ctx context.Context, tl *store.Timelapse, x *store.TimelapseExport, frames []*store.TimelapseFrame, out string) error {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	src := e.TimelapseDir(tl.ID)
	last := time.Now()
	for i, fr := range frames {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ext := filepath.Ext(fr.Path)
		name := fmt.Sprintf("%06d_%s%s", i+1, time.UnixMilli(fr.CapturedAt).UTC().Format("20060102-150405"), ext)
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: time.UnixMilli(fr.CapturedAt)})
		if err != nil {
			return err
		}
		r, err := os.Open(filepath.Join(src, filepath.FromSlash(fr.Path)))
		if err != nil {
			continue // deleted by retention meanwhile
		}
		_, err = io.Copy(w, r)
		r.Close()
		if err != nil {
			return err
		}
		if time.Since(last) > 2*time.Second {
			x.Progress, last = float64(i+1)/float64(len(frames)), time.Now()
			_ = e.st.UpdateTimelapseExport(ctx, x)
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return f.Close()
}

func (e *Engine) encodeFrames(ctx context.Context, tl *store.Timelapse, x *store.TimelapseExport, req ExportRequest, frames []*store.TimelapseFrame, out string) error {
	src := e.TimelapseDir(tl.ID)
	list := out + ".txt"
	lf, err := os.Create(list)
	if err != nil {
		return err
	}
	defer os.Remove(list)
	dur := strconv.FormatFloat(1/req.FPS, 'f', 6, 64)
	bw := bufio.NewWriter(lf)
	var lastPath string
	for _, fr := range frames {
		p := filepath.ToSlash(filepath.Join(src, filepath.FromSlash(fr.Path)))
		fmt.Fprintf(bw, "file '%s'\nduration %s\n", strings.ReplaceAll(p, "'", `'\''`), dur)
		lastPath = p
	}
	fmt.Fprintf(bw, "file '%s'\n", strings.ReplaceAll(lastPath, "'", `'\''`)) // the concat demuxer drops the last duration otherwise
	if err := bw.Flush(); err != nil {
		return err
	}
	lf.Close()

	// Output size: the requested width, or the first frame's; frames of other sizes are letterboxed.
	fw, fh := frames[0].Width, frames[0].Height
	w := fw
	if req.Width > 0 {
		w = req.Width
	} else if req.Format == "gif" && w > 640 {
		w = 640
	}
	w &^= 1
	h := int(float64(fh)*float64(w)/float64(max(fw, 1))+0.5) &^ 1
	chain := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:flags=lanczos,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1", w, h, w, h)
	if req.Deflicker {
		chain += ",deflicker=size=5"
	}
	crf := map[string]map[string]string{
		"mp4":  {"high": "18", "medium": "23", "small": "28"},
		"webm": {"high": "24", "medium": "32", "small": "40"},
	}
	fpsArg := strconv.FormatFloat(req.FPS, 'f', 3, 64)
	args := []string{"-hide_banner", "-loglevel", "error", "-nostats", "-progress", "pipe:1",
		"-f", "concat", "-safe", "0", "-i", list}
	switch req.Format {
	case "mp4":
		args = append(args, "-vf", chain+",format=yuv420p", "-r", fpsArg, "-c:v", "libx264", "-preset", "veryfast",
			"-crf", crf["mp4"][req.Quality], "-movflags", "+faststart")
	case "webm":
		args = append(args, "-vf", chain+",format=yuv420p", "-r", fpsArg, "-c:v", "libvpx-vp9", "-b:v", "0",
			"-crf", crf["webm"][req.Quality], "-deadline", "good", "-cpu-used", "4", "-row-mt", "1")
	case "gif":
		colors := map[string]string{"high": "256", "medium": "128", "small": "64"}[req.Quality]
		args = append(args, "-filter_complex", chain+",split[a][b];[a]palettegen=max_colors="+colors+":stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=4",
			"-r", fpsArg, "-loop", "0")
	}
	args = append(args, "-an", "-y", out)
	cmd := lowPriority(ctx, e.cfg.FFmpeg, args)
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}
	total := float64(len(frames))
	last := time.Now()
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "frame="); ok && time.Since(last) > 2*time.Second {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				x.Progress, last = math.Min(0.99, float64(n)/total), time.Now()
				_ = e.st.UpdateTimelapseExport(ctx, x)
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("ffmpeg: %s", lastLine(msg))
	}
	return nil
}

func slugify(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "timelapse"
	}
	return out
}
