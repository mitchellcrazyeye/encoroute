package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"signalmedia.live/encoroute/internal/auth"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/store"
)

// checkInputRefs validates the ids an input points at.
func (s *Server) checkInputRefs(ctx context.Context, in *store.Input) error {
	if in.Mode == "file" {
		if err := s.validateMediaOptions(ctx, in.MediaOptions); err != nil {
			return err
		}
	}
	if in.BackupInputID != "" {
		b, err := s.Store.GetInput(ctx, in.BackupInputID)
		if err != nil {
			return errors.New("backup_input_id does not exist")
		}
		if b.BackupInputID == in.ID {
			return errors.New("two inputs cannot be each other's backup")
		}
	}
	if in.SlateID != "" {
		if _, err := s.Store.GetSlate(ctx, in.SlateID); err != nil {
			return errors.New("slate_id does not exist")
		}
	}
	if in.RecordStorageID != "" {
		if _, err := s.Store.GetStorageTarget(ctx, in.RecordStorageID); err != nil {
			return errors.New("record_storage_id does not exist")
		}
	}
	if in.DVRArchiveStorageID != "" {
		if _, err := s.Store.GetStorageTarget(ctx, in.DVRArchiveStorageID); err != nil {
			return errors.New("dvr_archive_storage_id does not exist")
		}
	}
	return nil
}

// ── transcode profiles ──────────────────────────────────────────────────────

type renditionRequest struct {
	Name        string  `json:"name"`
	VideoCodec  string  `json:"video_codec"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	ScaleMode   string  `json:"scale_mode"`
	FPS         string  `json:"fps"`
	FPSMode     string  `json:"fps_mode"`
	RateControl string  `json:"rate_control"`
	Bitrate     int     `json:"bitrate"`
	MaxBitrate  int     `json:"max_bitrate"`
	GOPSeconds  float64 `json:"gop_seconds"`
	BFrames     int     `json:"b_frames"`
	Preset      string  `json:"preset"`
	H264Profile string  `json:"h264_profile"`
	// Read-only fields a GET returns; accepted and ignored so a profile can be sent back as read.
	ID       string `json:"id,omitempty"`
	Position int    `json:"position,omitempty"`
}

type profileRequest struct {
	Name         *string             `json:"name"`
	HWAccel      *string             `json:"hw_accel"`
	AudioCodec   *string             `json:"audio_codec"`
	AudioBitrate *int                `json:"audio_bitrate"`
	AudioRate    *int                `json:"audio_rate"`
	Loudnorm     *bool               `json:"loudnorm"`
	ExtraRaw     *map[string]any     `json:"extra"`
	Renditions   *[]renditionRequest `json:"renditions"`
}

var fpsRe = regexp.MustCompile(`^\d{1,3}(/\d{1,5})?$`)
var presetRe = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

func applyProfile(p *store.Profile, req profileRequest) error {
	if req.Name != nil {
		p.Name = strings.TrimSpace(*req.Name)
	}
	if req.HWAccel != nil {
		p.HWAccel = *req.HWAccel
	}
	if req.AudioCodec != nil {
		p.AudioCodec = *req.AudioCodec
	}
	if req.AudioBitrate != nil {
		p.AudioBitrate = *req.AudioBitrate
	}
	if req.AudioRate != nil {
		p.AudioRate = *req.AudioRate
	}
	if req.Loudnorm != nil {
		p.Loudnorm = *req.Loudnorm
	}
	if req.ExtraRaw != nil {
		ex := *req.ExtraRaw
		for k, v := range ex {
			switch k {
			case "crf":
				f, ok := v.(float64)
				if !ok || f < 0 || f > 51 {
					return errors.New("extra.crf must be 0–51")
				}
			default:
				return fmt.Errorf("extra.%s is not an allowed option (allowed: crf)", k)
			}
		}
		p.Extra = mustJSON(ex)
	}
	if req.Renditions != nil {
		p.Renditions = nil
		for _, rr := range *req.Renditions {
			p.Renditions = append(p.Renditions, &store.Rendition{ID: ids.New(), Name: strings.TrimSpace(rr.Name),
				VideoCodec: rr.VideoCodec, Width: rr.Width, Height: rr.Height, ScaleMode: rr.ScaleMode, FPS: rr.FPS,
				FPSMode: rr.FPSMode, RateControl: rr.RateControl, Bitrate: rr.Bitrate, MaxBitrate: rr.MaxBitrate,
				GOPSeconds: rr.GOPSeconds, BFrames: rr.BFrames, Preset: rr.Preset, H264Profile: rr.H264Profile})
		}
	}
	if p.Name == "" || len(p.Name) > 100 {
		return errors.New("name is required (max 100 characters)")
	}
	switch p.HWAccel {
	case "auto", "none", "nvenc", "qsv", "vaapi":
	default:
		return errors.New("hw_accel must be auto, none, nvenc, qsv or vaapi")
	}
	switch p.AudioCodec {
	case "", "copy", "aac", "opus", "mp3", "ac3":
	default:
		return errors.New("audio_codec must be copy, aac, opus, mp3 or ac3")
	}
	if p.AudioBitrate < 0 || p.AudioBitrate > 1_000_000 || p.AudioRate < 0 || p.AudioRate > 192000 {
		return errors.New("audio_bitrate or audio_rate out of range")
	}
	if len(p.Renditions) == 0 || len(p.Renditions) > 8 {
		return errors.New("renditions must list 1 to 8 entries")
	}
	names := map[string]bool{}
	for i, r := range p.Renditions {
		if r.Name == "" {
			r.Name = fmt.Sprintf("r%d", i)
		}
		if names[r.Name] {
			return fmt.Errorf("rendition names must be unique (%q)", r.Name)
		}
		names[r.Name] = true
		switch r.VideoCodec {
		case "copy", "h264", "h265":
		case "":
			r.VideoCodec = "h264"
		default:
			return fmt.Errorf("renditions[%d].video_codec must be copy, h264 or h265", i)
		}
		if r.ScaleMode == "" {
			r.ScaleMode = "fit"
		}
		if r.FPSMode == "" {
			r.FPSMode = "drop_dup"
		}
		if r.RateControl == "" {
			r.RateControl = "cbr"
		}
		if r.GOPSeconds == 0 {
			r.GOPSeconds = 2
		}
		if r.ScaleMode != "fit" && r.ScaleMode != "fill" && r.ScaleMode != "stretch" {
			return fmt.Errorf("renditions[%d].scale_mode must be fit, fill or stretch", i)
		}
		if r.FPSMode != "drop_dup" && r.FPSMode != "interpolate" {
			return fmt.Errorf("renditions[%d].fps_mode must be drop_dup or interpolate", i)
		}
		if r.RateControl != "cbr" && r.RateControl != "vbr" && r.RateControl != "crf" {
			return fmt.Errorf("renditions[%d].rate_control must be cbr, vbr or crf", i)
		}
		if r.Width < 0 || r.Width > 7680 || r.Height < 0 || r.Height > 4320 || r.Width%2 != 0 || r.Height%2 != 0 {
			return fmt.Errorf("renditions[%d]: width and height must be even, up to 7680x4320", i)
		}
		if r.FPS != "" && !fpsRe.MatchString(r.FPS) {
			return fmt.Errorf("renditions[%d].fps must look like 30 or 30000/1001", i)
		}
		if r.Bitrate < 0 || r.Bitrate > 200_000_000 || r.MaxBitrate < 0 || r.MaxBitrate > 200_000_000 {
			return fmt.Errorf("renditions[%d]: bitrate out of range", i)
		}
		if r.GOPSeconds < 0.25 || r.GOPSeconds > 20 || r.BFrames < 0 || r.BFrames > 4 {
			return fmt.Errorf("renditions[%d]: gop_seconds must be 0.25–20 and b_frames 0–4", i)
		}
		if r.Preset != "" && !presetRe.MatchString(r.Preset) {
			return fmt.Errorf("renditions[%d].preset must be a plain encoder preset name", i)
		}
		switch r.H264Profile {
		case "", "baseline", "main", "high":
		default:
			return fmt.Errorf("renditions[%d].h264_profile must be baseline, main or high", i)
		}
		if r.VideoCodec == "copy" {
			r.Width, r.Height, r.FPS, r.Bitrate, r.MaxBitrate = 0, 0, "", 0, 0
		}
	}
	return nil
}

func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	ps, err := s.Store.ListProfiles(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, List[*store.Profile]{Data: ps})
}

func (s *Server) getProfile(w http.ResponseWriter, r *http.Request) {
	p, err := s.Store.GetProfile(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "profile")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) createProfile(w http.ResponseWriter, r *http.Request) {
	var req profileRequest
	if !s.decode(w, r, &req) {
		return
	}
	p := &store.Profile{ID: ids.New(), HWAccel: "auto"}
	if err := applyProfile(p, req); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveProfile(r.Context(), p, true); err != nil {
		s.storeErr(w, r, err, "profile (name)")
		return
	}
	s.audit(r, "profile.create", "profile", p.ID, map[string]any{"name": p.Name})
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) updateProfile(w http.ResponseWriter, r *http.Request) {
	var req profileRequest
	if !s.decode(w, r, &req) {
		return
	}
	p, err := s.Store.GetProfile(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "profile")
		return
	}
	if err := applyProfile(p, req); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveProfile(r.Context(), p, false); err != nil {
		s.storeErr(w, r, err, "profile (name)")
		return
	}
	s.audit(r, "profile.update", "profile", p.ID, nil)
	s.reconcile(r.Context()) // outputs using it restart with the new settings
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteProfile(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrConflict) {
			s.fail(w, r, http.StatusConflict, "the profile is used by a route; remove it from the route first")
			return
		}
		s.storeErr(w, r, err, "profile")
		return
	}
	s.audit(r, "profile.delete", "profile", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

// ── slates ──────────────────────────────────────────────────────────────────

type slateView struct {
	*store.Slate
	Conformed []string `json:"conformed"` // format hashes already prepared
}

func (s *Server) listSlates(w http.ResponseWriter, r *http.Request) {
	sl, err := s.Store.ListSlates(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]slateView, 0, len(sl))
	for _, x := range sl {
		out = append(out, slateView{Slate: x, Conformed: s.Engine.SlateConformStatus(x.ID)})
	}
	writeJSON(w, http.StatusOK, List[slateView]{Data: out})
}

// createSlate accepts multipart/form-data: file (PNG, JPEG or MP4/MOV up to 200 MB), name, audio.
func (s *Server) createSlate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 200<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		s.fail(w, r, http.StatusBadRequest, "send multipart/form-data with a file field (max 200 MB)")
		return
	}
	defer r.MultipartForm.RemoveAll()
	name := strings.TrimSpace(r.FormValue("name"))
	audio := r.FormValue("audio")
	if audio == "" {
		audio = "silence"
	}
	if name == "" || len(name) > 100 || (audio != "silence" && audio != "tone") {
		s.fail(w, r, http.StatusUnprocessableEntity, "name is required and audio must be silence or tone")
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, "file is required")
		return
	}
	defer f.Close()
	ext := strings.ToLower(filepath.Ext(hdr.Filename))
	kind := map[string]string{".png": "image", ".jpg": "image", ".jpeg": "image", ".mp4": "video", ".mov": "video"}[ext]
	if kind == "" {
		s.fail(w, r, http.StatusUnprocessableEntity, "file must be .png, .jpg, .mp4 or .mov")
		return
	}
	id := ids.New()
	dir := filepath.Join(s.Engine.Config().DataDir, "slates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.internal(w, r, err)
		return
	}
	dst := filepath.Join(dir, id+ext)
	out, err := os.Create(dst)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if _, err := io.Copy(out, f); err != nil {
		out.Close()
		os.Remove(dst)
		s.internal(w, r, err)
		return
	}
	out.Close()
	durMS, err := probeMedia(r.Context(), s.Engine.Config().FFmpeg, dst, kind)
	if err != nil {
		os.Remove(dst)
		s.fail(w, r, http.StatusUnprocessableEntity, "the file could not be read as "+kind+": "+err.Error())
		return
	}
	sl := &store.Slate{ID: id, Name: name, SourcePath: dst, Kind: kind, Audio: audio, DurationMS: durMS}
	if err := s.Store.CreateSlate(r.Context(), sl); err != nil {
		os.Remove(dst)
		s.internal(w, r, err)
		return
	}
	s.audit(r, "slate.create", "slate", id, map[string]any{"name": name, "kind": kind})
	writeJSON(w, http.StatusCreated, slateView{Slate: sl, Conformed: []string{}})
}

// probeMedia decodes one frame to prove the file is usable and returns a video's duration.
func probeMedia(ctx context.Context, ffmpeg, file, kind string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-i", file, "-frames:v", "1", "-f", "null", "-").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = msg[i+1:]
		}
		return 0, errors.New(msg)
	}
	if kind != "video" {
		return 0, nil
	}
	m := regexp.MustCompile(`Duration: (\d+):(\d+):(\d+)\.(\d+)`).FindStringSubmatch(string(out))
	if m == nil {
		return 0, nil
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec, _ := strconv.Atoi(m[3])
	cs, _ := strconv.Atoi(m[4])
	return ((h*60+mi)*60+sec)*1000 + cs*10, nil
}

func (s *Server) deleteSlate(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	sl, err := s.Store.GetSlate(r.Context(), id)
	if err != nil {
		s.storeErr(w, r, err, "slate")
		return
	}
	if sl.IsBuiltin {
		s.fail(w, r, http.StatusConflict, "the built-in slate cannot be deleted")
		return
	}
	if err := s.Store.DeleteSlate(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "slate")
		return
	}
	os.Remove(sl.SourcePath)
	s.Engine.DropSlateCache(id)
	s.audit(r, "slate.delete", "slate", id, nil)
	s.reconcile(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// ── failover control ────────────────────────────────────────────────────────

func (s *Server) switchInput(w http.ResponseWriter, r *http.Request) {
	var req struct {
		To string `json:"to"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	rt := s.Engine.Input(chi.URLParam(r, "id"))
	if rt == nil {
		s.fail(w, r, http.StatusNotFound, "input not found")
		return
	}
	if err := rt.SetManualSource(req.To); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.audit(r, "input.switch", "input", rt.ID, map[string]any{"to": req.To})
	time.Sleep(300 * time.Millisecond) // let the switch land before reporting status
	writeJSON(w, http.StatusOK, rt.Status())
}

// endInput ends an input's stream on purpose: it disables the input, which takes any backup or
// slate off air, disconnects the source and closes every output, so destinations such as
// YouTube see the broadcast end. The source cannot reconnect until the input is enabled again.
func (s *Server) endInput(w http.ResponseWriter, r *http.Request) {
	in, err := s.Store.GetInput(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "input")
		return
	}
	if in.Enabled {
		in.Enabled = false
		if err := s.Store.SaveInput(r.Context(), in, false); err != nil {
			s.storeErr(w, r, err, "input")
			return
		}
		s.audit(r, "input.end", "input", in.ID, nil)
		s.reconcile(r.Context())
	}
	writeJSON(w, http.StatusOK, s.inputView(in, ""))
}

// ── DVR ─────────────────────────────────────────────────────────────────────

func (s *Server) getDVR(w http.ResponseWriter, r *http.Request) {
	rt := s.Engine.Input(chi.URLParam(r, "id"))
	if rt == nil {
		s.fail(w, r, http.StatusNotFound, "input not found")
		return
	}
	st := rt.Status()
	if st.DVR == nil || !st.DVR.Running {
		s.fail(w, r, http.StatusConflict, "DVR is not enabled for this input")
		return
	}
	tok, exp := s.Engine.DVRToken(rt.ID, 6*time.Hour)
	writeJSON(w, http.StatusOK, map[string]any{
		"dvr":          st.DVR,
		"playlist_url": s.Engine.Config().PublicURL + "/hls/" + rt.ID + "/dvr.m3u8?token=" + tok,
		"expires_at":   exp.UnixMilli(),
	})
}

// ── clips ───────────────────────────────────────────────────────────────────

func (s *Server) createClip(w http.ResponseWriter, r *http.Request) {
	var req engine.ClipRequest
	if !s.decode(w, r, &req) {
		return
	}
	if req.Destination == "" {
		req.Destination = "local"
	}
	if req.StartAt != 0 || req.EndAt != 0 {
		// An absolute range, possibly from the DVR archive.
		if req.EndAt <= req.StartAt || req.EndAt-req.StartAt > 3600*1000 || req.StartAt <= 0 {
			s.fail(w, r, http.StatusUnprocessableEntity, "start_at and end_at (unix ms) must span 1 ms to 1 hour")
			return
		}
		req.Seconds = int((req.EndAt - req.StartAt + 999) / 1000)
		req.EndOffset = int(max(0, time.Now().UnixMilli()-req.EndAt) / 1000)
	} else {
		if req.Seconds == 0 {
			req.Seconds = 30
		}
		if req.Seconds < 1 || req.Seconds > 3600 || req.EndOffset < 0 || req.EndOffset > 7*24*3600 {
			s.fail(w, r, http.StatusUnprocessableEntity, "seconds must be 1–3600 and end_offset 0–604800")
			return
		}
	}
	if req.Destination != "local" && req.Destination != "s3" && req.Destination != "both" {
		s.fail(w, r, http.StatusUnprocessableEntity, "destination must be local, s3 or both")
		return
	}
	if p := auth.PrincipalFrom(r.Context()); p != nil {
		req.RequestedBy = p.ID
	}
	id := chi.URLParam(r, "id")
	c, err := s.Engine.CreateClip(r.Context(), id, req)
	if err != nil {
		switch {
		case errors.Is(err, engine.ErrNotFound):
			s.fail(w, r, http.StatusNotFound, "input not found")
		case errors.Is(err, engine.ErrNoDVR):
			s.fail(w, r, http.StatusConflict, "DVR is not enabled for this input: set dvr_enabled first")
		default:
			s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		}
		return
	}
	s.audit(r, "clip.create", "clip", c.ID, map[string]any{"input_id": id, "seconds": c.Seconds})
	writeJSON(w, http.StatusAccepted, map[string]any{"clip_id": c.ID, "status": c.Status,
		"status_url": "/api/v1/clips/" + c.ID})
}

func (s *Server) listClips(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	cs, err := s.Store.ListClips(r.Context(), r.URL.Query().Get("input_id"), n)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, List[*store.Clip]{Data: cs})
}

func (s *Server) getClip(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetClip(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "clip")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) downloadClip(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetClip(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "clip")
		return
	}
	if c.Status != "ready" {
		s.fail(w, r, http.StatusConflict, "the clip is "+c.Status)
		return
	}
	s.serveStored(w, r, c.LocalPath, c.StorageID, c.ObjectKey, "clip-"+c.ID+".mp4")
}

func (s *Server) deleteClip(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetClip(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "clip")
		return
	}
	if err := s.Store.DeleteClip(r.Context(), c.ID); err != nil {
		s.storeErr(w, r, err, "clip")
		return
	}
	if c.LocalPath != "" {
		os.Remove(c.LocalPath)
	}
	s.audit(r, "clip.delete", "clip", c.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

// serveStored sends a local file, or redirects to the object in S3 (presigned for 1 h).
func (s *Server) serveStored(w http.ResponseWriter, r *http.Request, local, storageID, key, name string) {
	if r.URL.Query().Get("link") == "1" {
		// The dashboard cannot put its bearer token on a plain link: hand it a short-lived signed URL.
		tok, exp := s.Engine.PlaybackToken("dl:"+r.URL.Path, 10*time.Minute)
		writeJSON(w, http.StatusOK, map[string]any{"url": "/api/v1/dl?p=" + url.QueryEscape(r.URL.Path) + "&t=" + tok, "expires_at": exp.UnixMilli()})
		return
	}
	if local != "" {
		if _, err := os.Stat(local); err == nil {
			w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
			http.ServeFile(w, r, local)
			return
		}
	}
	if storageID != "" && key != "" {
		if p, err := s.Engine.LocalObjectPath(r.Context(), storageID, key); err == nil {
			w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
			http.ServeFile(w, r, p)
			return
		}
		u, err := s.Engine.ObjectURL(r.Context(), storageID, key, time.Hour)
		if err == nil && u != "" {
			http.Redirect(w, r, u, http.StatusFound)
			return
		}
		if err != nil {
			s.fail(w, r, http.StatusBadGateway, "cannot sign the storage URL: "+err.Error())
			return
		}
	}
	s.fail(w, r, http.StatusGone, "the file is no longer available")
}

// ── recordings ──────────────────────────────────────────────────────────────

func (s *Server) startRecording(w http.ResponseWriter, r *http.Request) {
	rt := s.Engine.Input(chi.URLParam(r, "id"))
	if rt == nil {
		s.fail(w, r, http.StatusNotFound, "input not found")
		return
	}
	var req struct {
		Trigger string `json:"trigger"` // "manual" from the dashboard; API callers default to "api"
	}
	if r.ContentLength != 0 && !s.decode(w, r, &req) {
		return
	}
	trigger := "api"
	if req.Trigger == "manual" {
		trigger = "manual"
	}
	rec, err := rt.StartRecording(trigger)
	if err != nil {
		s.fail(w, r, http.StatusConflict, err.Error())
		return
	}
	s.audit(r, "recording.start", "recording", rec.ID, map[string]any{"input_id": rt.ID})
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) stopRecording(w http.ResponseWriter, r *http.Request) {
	rec, err := s.Store.GetRecording(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "recording")
		return
	}
	if rec.Status != "recording" {
		s.fail(w, r, http.StatusConflict, "the recording is "+rec.Status)
		return
	}
	rt := s.Engine.Input(rec.InputID)
	if rt == nil || !rt.StopRecording(rec.ID) {
		s.fail(w, r, http.StatusConflict, "the recording is not running")
		return
	}
	s.audit(r, "recording.stop", "recording", rec.ID, nil)
	rec, _ = s.Store.GetRecording(r.Context(), rec.ID)
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) listRecordings(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rs, err := s.Store.ListRecordings(r.Context(), r.URL.Query().Get("input_id"), n)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, List[*store.Recording]{Data: rs})
}

func (s *Server) getRecording(w http.ResponseWriter, r *http.Request) {
	rec, err := s.Store.GetRecording(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "recording")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) downloadRecordingFile(w http.ResponseWriter, r *http.Request) {
	rec, err := s.Store.GetRecording(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "recording")
		return
	}
	fid := chi.URLParam(r, "file")
	for _, f := range rec.Files {
		if f.ID == fid {
			s.serveStored(w, r, f.LocalPath, f.StorageID, f.ObjectKey, rec.ID+"-"+filepath.Base(f.LocalPath+f.ObjectKey))
			return
		}
	}
	s.fail(w, r, http.StatusNotFound, "file not found")
}

func (s *Server) deleteRecording(w http.ResponseWriter, r *http.Request) {
	rec, err := s.Store.GetRecording(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "recording")
		return
	}
	if rec.Status == "recording" || rec.Status == "finalizing" {
		s.fail(w, r, http.StatusConflict, "stop the recording before deleting it")
		return
	}
	if err := s.Store.DeleteRecording(r.Context(), rec.ID); err != nil {
		s.storeErr(w, r, err, "recording")
		return
	}
	os.RemoveAll(filepath.Join(s.Engine.Config().DataDir, "recordings", rec.ID))
	s.audit(r, "recording.delete", "recording", rec.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

// ── system ──────────────────────────────────────────────────────────────────

func (s *Server) systemCapabilities(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Engine.Capabilities())
}

func (s *Server) systemEncoders(w http.ResponseWriter, r *http.Request) {
	ps := s.Engine.Processors()
	video := 0
	for _, p := range ps {
		if p.VideoEncode && p.State == "running" {
			video++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"video_encoders_running": video, "data": ps})
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

var (
	dlClip   = regexp.MustCompile(`^/api/v1/clips/([0-9A-Z]{26})/download$`)
	dlExport = regexp.MustCompile(`^/api/v1/timelapse-exports/([0-9A-Z]{26})/download$`)
	dlFile   = regexp.MustCompile(`^/api/v1/recordings/([0-9A-Z]{26})/files/([0-9A-Z]{26})/download$`)
)

// signedDownload serves a download link signed by serveStored (no login needed while it is valid).
func (s *Server) signedDownload(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("p")
	if s.Engine == nil || !s.Engine.CheckToken("dl:"+p, r.URL.Query().Get("t")) {
		s.fail(w, r, http.StatusForbidden, "this download link is invalid or has expired")
		return
	}
	rc := chi.NewRouteContext()
	r2 := r.Clone(r.Context())
	r2.URL.RawQuery = ""
	switch {
	case dlClip.MatchString(p):
		m := dlClip.FindStringSubmatch(p)
		rc.URLParams.Add("id", m[1])
		s.downloadClip(w, r2.WithContext(context.WithValue(r2.Context(), chi.RouteCtxKey, rc)))
	case dlExport.MatchString(p):
		rc.URLParams.Add("id", dlExport.FindStringSubmatch(p)[1])
		s.downloadExport(w, r2.WithContext(context.WithValue(r2.Context(), chi.RouteCtxKey, rc)))
	case dlFile.MatchString(p):
		m := dlFile.FindStringSubmatch(p)
		rc.URLParams.Add("id", m[1])
		rc.URLParams.Add("file", m[2])
		s.downloadRecordingFile(w, r2.WithContext(context.WithValue(r2.Context(), chi.RouteCtxKey, rc)))
	default:
		s.fail(w, r, http.StatusNotFound, "unknown download")
	}
}
