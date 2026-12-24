package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"signalmedia.live/encoroute/internal/store"
)

// Media library (ARCHITECTURE §3.4c). Uploads are prepared once: streams whose codecs already fit
// (H.264/H.265 video, AAC 48 kHz stereo audio) are copied into a fast-start MP4 (M4A for audio),
// anything else is encoded once, at the lowest priority. File inputs then play the prepared file
// by copying it, so playback never encodes.

// MediaOptions is a file input's playlist and playback settings (inputs.media_options).
type MediaOptions struct {
	Items   []string `json:"items"`
	Start   string   `json:"start"`  // restart (from the top whenever it starts) | resume | live (as if always playing)
	AtEnd   string   `json:"at_end"` // loop | stop
	Shuffle bool     `json:"shuffle"`
}

// ParseMediaOptions decodes and validates a file input's options, filling defaults.
func ParseMediaOptions(raw json.RawMessage) (MediaOptions, error) {
	o := MediaOptions{}
	if len(raw) > 0 && string(raw) != "null" {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&o); err != nil {
			return o, fmt.Errorf("invalid media_options: %w", err)
		}
	}
	if o.Start == "" {
		o.Start = "restart"
	}
	if o.AtEnd == "" {
		o.AtEnd = "loop"
	}
	switch o.Start {
	case "restart", "resume", "live":
	default:
		return o, fmt.Errorf("media_options.start must be restart, resume or live")
	}
	switch o.AtEnd {
	case "loop", "stop":
	default:
		return o, fmt.Errorf("media_options.at_end must be loop or stop")
	}
	if len(o.Items) == 0 {
		return o, fmt.Errorf("add at least one file from the media library")
	}
	if len(o.Items) > 500 {
		return o, fmt.Errorf("a playlist holds at most 500 files")
	}
	if o.Items == nil {
		o.Items = []string{}
	}
	return o, nil
}

// MediaDir is where prepared library files live.
func (e *Engine) MediaDir() string { return filepath.Join(e.cfg.DataDir, "media") }

// MediaIncomingDir holds uploads until they are prepared.
func (e *Engine) MediaIncomingDir() string { return filepath.Join(e.cfg.DataDir, "media", "incoming") }

// MediaFile is the prepared file's absolute path ("" if not ready).
func (e *Engine) MediaFile(m *store.MediaItem) string {
	if m.Path == "" {
		return ""
	}
	return filepath.Join(e.MediaDir(), filepath.Base(m.Path))
}

// MediaThumb is a video item's thumbnail path ("" if none).
func (e *Engine) MediaThumb(m *store.MediaItem) string {
	p := filepath.Join(e.MediaDir(), m.ID+".jpg")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// RemoveMediaFiles deletes an item's prepared file, thumbnail and any leftover upload.
func (e *Engine) RemoveMediaFiles(id string) {
	for _, dir := range []string{e.MediaDir(), e.MediaIncomingDir()} {
		matches, _ := filepath.Glob(filepath.Join(dir, id+".*"))
		for _, m := range matches {
			_ = os.Remove(m)
		}
		_ = os.Remove(filepath.Join(dir, id))
	}
}

// MediaProgress reports preparation progress (0–1) for items being processed.
func (e *Engine) MediaProgress(id string) (float64, bool) {
	v, ok := e.mediaProg.Load(id)
	if !ok {
		return 0, false
	}
	return v.(float64), true
}

func (e *Engine) ffprobePath() string {
	dir, base := filepath.Split(e.cfg.FFmpeg)
	if strings.HasPrefix(strings.ToLower(base), "ffmpeg") {
		return dir + "ffprobe" + strings.TrimPrefix(strings.ToLower(base), "ffmpeg")
	}
	return "ffprobe"
}

type probeStream struct {
	Index       int    `json:"index"`
	CodecType   string `json:"codec_type"`
	CodecName   string `json:"codec_name"`
	PixFmt      string `json:"pix_fmt"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	SampleRate  string `json:"sample_rate"`
	Channels    int    `json:"channels"`
	Disposition struct {
		AttachedPic int `json:"attached_pic"`
	} `json:"disposition"`
}

type probeResult struct {
	Streams []probeStream `json:"streams"`
	Format  struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

func (p *probeResult) first(kind string) *probeStream {
	for i := range p.Streams {
		s := &p.Streams[i]
		if s.CodecType == kind && (kind != "video" || s.Disposition.AttachedPic == 0) {
			return s
		}
	}
	return nil
}

func (p *probeResult) duration() time.Duration {
	f, _ := strconv.ParseFloat(p.Format.Duration, 64)
	return time.Duration(f * float64(time.Second))
}

func (e *Engine) probe(ctx context.Context, path string) (*probeResult, error) {
	cmd := exec.CommandContext(ctx, e.ffprobePath(), "-v", "error", "-print_format", "json", "-show_streams", "-show_format", path)
	stderr := &tailBuffer{max: 1024}
	cmd.Stderr = stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("not a media file we can read: %s", msg)
	}
	var p probeResult
	if err := json.Unmarshal(out, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// mediaPlan is what preparing an upload will do.
type mediaPlan struct {
	kind         string
	video, audio *probeStream
	copyVideo    bool
	copyAudio    bool
	silentAudio  bool // video without sound: add a silent track so every item has the same layout
	ext          string
}

func planMedia(p *probeResult, level string) (*mediaPlan, error) {
	pl := &mediaPlan{video: p.first("video"), audio: p.first("audio")}
	switch {
	case pl.video != nil:
		pl.kind, pl.ext = "video", ".mp4"
	case pl.audio != nil:
		pl.kind, pl.ext = "audio", ".m4a"
	default:
		return nil, errors.New("no video or audio found in this file")
	}
	if v := pl.video; v != nil {
		switch v.CodecName {
		case "h264":
			pl.copyVideo = v.PixFmt == "yuv420p" || v.PixFmt == "yuvj420p"
		case "hevc":
			pl.copyVideo = v.PixFmt == "yuv420p" || v.PixFmt == "yuvj420p" || v.PixFmt == "yuv420p10le"
		}
	}
	if a := pl.audio; a != nil {
		pl.copyAudio = a.CodecName == "aac" && a.SampleRate == "48000" && a.Channels == 2 && level == "original"
	} else {
		pl.silentAudio = true
	}
	return pl, nil
}

func (pl *mediaPlan) args(in, out, level string) []string {
	a := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", in}
	if pl.silentAudio {
		a = append(a, "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo")
	}
	if pl.video != nil {
		a = append(a, "-map", fmt.Sprintf("0:%d", pl.video.Index))
		if pl.copyVideo {
			a = append(a, "-c:v", "copy")
		} else {
			// Encoded once, here, so playing it never has to.
			a = append(a, "-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2", "-c:v", "libx264", "-preset", "veryfast", "-crf", "20",
				"-pix_fmt", "yuv420p", "-force_key_frames", "expr:gte(t,n_forced*2)")
		}
	}
	switch {
	case pl.silentAudio:
		a = append(a, "-map", "1:a", "-c:a", "aac", "-b:a", "128k", "-shortest")
	case pl.copyAudio:
		a = append(a, "-map", fmt.Sprintf("0:%d", pl.audio.Index), "-c:a", "copy")
	default:
		a = append(a, "-map", fmt.Sprintf("0:%d", pl.audio.Index))
		switch level {
		case "normalize":
			a = append(a, "-af", "loudnorm=I=-16:TP=-1.5:LRA=11")
		case "background":
			a = append(a, "-af", "loudnorm=I=-24:TP=-2:LRA=11")
		}
		a = append(a, "-c:a", "aac", "-b:a", "192k", "-ar", "48000", "-ac", "2")
	}
	return append(a, "-sn", "-dn", "-map_metadata", "-1", "-movflags", "+faststart",
		"-progress", "pipe:1", "-nostats", out)
}

// PrepareMedia prepares an uploaded file in the background (one at a time) and updates its row.
func (e *Engine) PrepareMedia(m *store.MediaItem, upload string) {
	e.mediaProg.Store(m.ID, 0.0)
	go func() {
		defer e.mediaProg.Delete(m.ID)
		e.mediaSem <- struct{}{}
		defer func() { <-e.mediaSem }()
		err := e.prepareMedia(e.ctx, m, upload)
		_ = os.Remove(upload)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err != nil {
			e.log.Warn("media preparation failed", "media", m.ID, "err", err)
			e.RemoveMediaFiles(m.ID)
			m.Status, m.Error, m.Path = "failed", err.Error(), ""
		} else {
			m.Status, m.Error = "ready", ""
		}
		if err := e.st.SaveMedia(ctx, m, false); err != nil && !errors.Is(err, store.ErrNotFound) {
			e.log.Warn("save media", "media", m.ID, "err", err)
		}
	}()
}

func (e *Engine) prepareMedia(ctx context.Context, m *store.MediaItem, upload string) error {
	if err := os.MkdirAll(e.MediaDir(), 0o755); err != nil {
		return err
	}
	p, err := e.probe(ctx, upload)
	if err != nil {
		return err
	}
	pl, err := planMedia(p, m.Level)
	if err != nil {
		return err
	}
	dur := p.duration()
	if dur <= 0 {
		return errors.New("this file has no duration (is it a still image or a live stream?)")
	}
	if !pl.copyVideo && pl.video != nil {
		if c := e.Capabilities(); c.Error != "" {
			return fmt.Errorf("cannot convert video: %s", c.Error)
		}
	}
	out := filepath.Join(e.MediaDir(), m.ID+pl.ext)
	tmp := filepath.Join(e.MediaIncomingDir(), m.ID+".part"+pl.ext)
	cmd := lowPriority(ctx, e.cfg.FFmpeg, pl.args(upload, tmp, m.Level))
	stderr := &tailBuffer{max: 2048}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot start ffmpeg: %w", err)
	}
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "out_time_us="); ok {
			if us, err := strconv.ParseInt(v, 10, 64); err == nil && us > 0 {
				e.mediaProg.Store(m.ID, min(0.99, float64(us)/float64(dur.Microseconds())))
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		_ = os.Remove(tmp)
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("preparing failed: %s", msg)
		}
		return fmt.Errorf("preparing failed: %w", err)
	}
	if err := os.Rename(tmp, out); err != nil {
		return err
	}
	q, err := e.probe(ctx, out)
	if err != nil {
		return err
	}
	st, _ := os.Stat(out)
	m.Kind, m.Path, m.Bytes = pl.kind, filepath.Base(out), st.Size()
	m.DurationMS = q.duration().Milliseconds()
	m.VideoConverted, m.AudioConverted = pl.video != nil && !pl.copyVideo, pl.audio != nil && !pl.copyAudio
	if v := q.first("video"); v != nil {
		m.Width, m.Height, m.VideoCodec = v.Width, v.Height, v.CodecName
	}
	if a := q.first("audio"); a != nil {
		m.AudioCodec = a.CodecName
	}
	if pl.video != nil { // a small poster frame for the library (one decoded frame)
		at := min(1.0, dur.Seconds()/2)
		th := exec.CommandContext(ctx, e.cfg.FFmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y",
			"-ss", strconv.FormatFloat(at, 'f', 2, 64), "-i", out, "-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "5",
			filepath.Join(e.MediaDir(), m.ID+".jpg"))
		if err := th.Run(); err != nil {
			e.log.Warn("media thumbnail", "media", m.ID, "err", err)
		}
	}
	return nil
}

// cleanMediaIncoming removes uploads left over from a restart.
func (e *Engine) cleanMediaIncoming() {
	entries, _ := os.ReadDir(e.MediaIncomingDir())
	for _, en := range entries {
		_ = os.Remove(filepath.Join(e.MediaIncomingDir(), en.Name()))
	}
}

