package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/store"
)

// ── timelapses ──────────────────────────────────────────────────────────────

type timelapseView struct {
	*store.Timelapse
	Status engine.TimelapseStatus `json:"status"`
	Frames store.FrameStats       `json:"frames"`
}

func (s *Server) timelapseView(ctx context.Context, t *store.Timelapse) timelapseView {
	v := timelapseView{Timelapse: t, Status: engine.TimelapseStatus{State: "disabled"}}
	if s.Engine != nil && t.Enabled {
		v.Status = s.Engine.TimelapseStatus(t.ID)
	}
	v.Frames, _ = s.Store.TimelapseFrameStats(ctx, t.ID)
	return v
}

type timelapseRequest struct {
	RouteID    *string         `json:"route_id"`
	Name       *string         `json:"name"`
	Enabled    *bool           `json:"enabled"`
	IntervalS  *int            `json:"interval_s"`
	Format     *string         `json:"format"`
	Quality    *int            `json:"quality"`
	Width      *int            `json:"width"`
	StartAt    *int64          `json:"start_at"`
	EndAt      *int64          `json:"end_at"`
	DayStart   *string         `json:"day_start"`
	DayEnd     *string         `json:"day_end"`
	Timezone   *string         `json:"timezone"`
	KeepDays   *int            `json:"keep_days"`
	UIPosition json.RawMessage `json:"ui_position"`
	// Read-only fields a client may send back unchanged.
	ID        any `json:"id"`
	Status    any `json:"status"`
	Frames    any `json:"frames"`
	CreatedAt any `json:"created_at"`
	UpdatedAt any `json:"updated_at"`
}

func (s *Server) applyTimelapse(ctx context.Context, t *store.Timelapse, req timelapseRequest, create bool) error {
	if create {
		if req.RouteID == nil {
			return errors.New("route_id is required")
		}
		if _, err := s.Store.GetRoute(ctx, *req.RouteID); err != nil {
			return errors.New("route not found")
		}
		t.RouteID = *req.RouteID
	}
	if req.Name != nil {
		t.Name = strings.TrimSpace(*req.Name)
	}
	if req.Enabled != nil {
		t.Enabled = *req.Enabled
	}
	if req.IntervalS != nil {
		t.IntervalS = *req.IntervalS
	}
	if req.Format != nil {
		t.Format = *req.Format
	}
	if req.Quality != nil {
		t.Quality = *req.Quality
	}
	if req.Width != nil {
		t.Width = *req.Width
	}
	if req.StartAt != nil {
		t.StartAt = *req.StartAt
	}
	if req.EndAt != nil {
		t.EndAt = *req.EndAt
	}
	if req.DayStart != nil {
		t.DayStart = strings.TrimSpace(*req.DayStart)
	}
	if req.DayEnd != nil {
		t.DayEnd = strings.TrimSpace(*req.DayEnd)
	}
	if req.Timezone != nil {
		t.Timezone = strings.TrimSpace(*req.Timezone)
	}
	if req.KeepDays != nil {
		t.KeepDays = *req.KeepDays
	}
	if req.UIPosition != nil {
		t.UIPosition = req.UIPosition
	}
	if t.Name == "" {
		t.Name = "Timelapse"
	}
	if t.Timezone == "" {
		t.Timezone = "UTC"
	}
	switch {
	case t.IntervalS < 1 || t.IntervalS > 86400:
		return errors.New("interval_s must be 1–86400")
	case t.Format != "jpeg" && t.Format != "png" && t.Format != "webp":
		return errors.New("format must be jpeg, png or webp")
	case t.Quality < 1 || t.Quality > 100:
		return errors.New("quality must be 1–100")
	case t.Width != 0 && (t.Width < 64 || t.Width > 7680):
		return errors.New("width must be 64–7680, or 0 for the source width")
	case t.KeepDays < 0 || t.KeepDays > 3650:
		return errors.New("keep_days must be 0–3650")
	case t.StartAt != 0 && t.EndAt != 0 && t.EndAt <= t.StartAt:
		return errors.New("end_at must be after start_at")
	case (t.DayStart == "") != (t.DayEnd == ""):
		return errors.New("set both day_start and day_end, or neither")
	case t.DayStart != "" && (!engine.ValidHHMM(t.DayStart) || !engine.ValidHHMM(t.DayEnd)):
		return errors.New("day_start and day_end must be HH:MM")
	}
	if _, err := time.LoadLocation(t.Timezone); err != nil {
		return errors.New("unknown timezone " + strconv.Quote(t.Timezone))
	}
	if t.Format == "webp" && s.Engine != nil && !s.Engine.Capabilities().Encoders["libwebp"] {
		return errors.New("this server's ffmpeg has no WebP encoder: use jpeg or png")
	}
	return nil
}

func (s *Server) listTimelapses(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListTimelapses(r.Context())
	if err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	out := make([]timelapseView, 0, len(list))
	for _, t := range list {
		out = append(out, s.timelapseView(r.Context(), t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Server) getTimelapse(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.GetTimelapse(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	writeJSON(w, http.StatusOK, s.timelapseView(r.Context(), t))
}

func (s *Server) createTimelapse(w http.ResponseWriter, r *http.Request) {
	var req timelapseRequest
	if !s.decode(w, r, &req) {
		return
	}
	t := &store.Timelapse{ID: ids.New(), Enabled: true, IntervalS: 60, Format: "jpeg", Quality: 85, Timezone: "UTC"}
	if err := s.applyTimelapse(r.Context(), t, req, true); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveTimelapse(r.Context(), t, true); err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	s.audit(r, "timelapse.create", "timelapse", t.ID, map[string]any{"name": t.Name, "interval_s": t.IntervalS})
	s.reconcile(r.Context())
	writeJSON(w, http.StatusCreated, s.timelapseView(r.Context(), t))
}

func (s *Server) updateTimelapse(w http.ResponseWriter, r *http.Request) {
	var req timelapseRequest
	if !s.decode(w, r, &req) {
		return
	}
	t, err := s.Store.GetTimelapse(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	if err := s.applyTimelapse(r.Context(), t, req, false); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveTimelapse(r.Context(), t, false); err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	if req.UIPosition == nil || req.Name != nil || req.IntervalS != nil || req.Enabled != nil {
		s.audit(r, "timelapse.update", "timelapse", t.ID, nil)
	}
	s.reconcile(r.Context())
	writeJSON(w, http.StatusOK, s.timelapseView(r.Context(), t))
}

func (s *Server) deleteTimelapse(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	exports, _ := s.Store.ListTimelapseExports(r.Context(), id)
	if err := s.Store.DeleteTimelapse(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	s.reconcile(r.Context())
	if s.Engine != nil {
		os.RemoveAll(s.Engine.TimelapseDir(id))
	}
	for _, x := range exports {
		if x.LocalPath != "" {
			os.Remove(x.LocalPath)
		}
	}
	s.audit(r, "timelapse.delete", "timelapse", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) captureTimelapse(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := s.Store.GetTimelapse(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	if s.Engine == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "media engine unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	if err := s.Engine.CaptureNow(ctx, id); err != nil {
		s.fail(w, r, http.StatusConflict, err.Error())
		return
	}
	f, err := s.Store.GetTimelapseFrame(r.Context(), id, 0)
	if err != nil {
		s.storeErr(w, r, err, "frame")
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// listFrames returns frames in a range (about `sample` of them spread evenly, default 500) and a
// token for the image URLs.
func (s *Server) listFrames(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := s.Store.GetTimelapse(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	q := r.URL.Query()
	from, _ := strconv.ParseInt(q.Get("from"), 10, 64)
	to, _ := strconv.ParseInt(q.Get("to"), 10, 64)
	sample := 500
	if v, err := strconv.Atoi(q.Get("sample")); err == nil && v >= 0 {
		sample = min(v, 5000)
	}
	frames, err := s.Store.ListTimelapseFrames(r.Context(), id, from, to, sample)
	if err != nil {
		s.storeErr(w, r, err, "frame")
		return
	}
	stats, _ := s.Store.TimelapseFrameStats(r.Context(), id)
	n, _ := s.Store.CountTimelapseFrames(r.Context(), id, from, to)
	tok, exp := "", time.Time{}
	if s.Engine != nil {
		tok, exp = s.Engine.TimelapseToken(id, 6*time.Hour)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": frames, "count": n, "stats": stats, "token": tok, "expires_at": exp.UnixMilli(),
		"image_url": "/api/v1/public/timelapses/" + id + "/frames/{frame}?token=" + tok,
	})
}

// frameImage serves one still. Authorised by a timelapse token so it works in <img> tags.
// {frame} is a frame id or "latest".
func (s *Server) frameImage(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if s.Engine == nil || !s.Engine.CheckTimelapseToken(id, r.URL.Query().Get("token")) {
		s.fail(w, r, http.StatusUnauthorized, "missing or invalid token")
		return
	}
	var fid int64
	if v := chi.URLParam(r, "frame"); v != "latest" {
		var err error
		if fid, err = strconv.ParseInt(v, 10, 64); err != nil || fid <= 0 {
			s.fail(w, r, http.StatusNotFound, "frame not found")
			return
		}
	}
	f, err := s.Store.GetTimelapseFrame(r.Context(), id, fid)
	if err != nil {
		s.storeErr(w, r, err, "frame")
		return
	}
	if fid != 0 {
		w.Header().Set("Cache-Control", "private, max-age=86400, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="frame-`+time.UnixMilli(f.CapturedAt).UTC().Format("20060102-150405")+filepath.Ext(f.Path)+`"`)
	}
	http.ServeFile(w, r, filepath.Join(s.Engine.TimelapseDir(id), filepath.FromSlash(f.Path)))
}

// ── exports ─────────────────────────────────────────────────────────────────

func (s *Server) createExport(w http.ResponseWriter, r *http.Request) {
	var req engine.ExportRequest
	if !s.decode(w, r, &req) {
		return
	}
	t, err := s.Store.GetTimelapse(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "timelapse")
		return
	}
	if req.StorageID != "" {
		st, err := s.Store.GetStorageTarget(r.Context(), req.StorageID)
		if err != nil || st.Kind != "s3" {
			s.fail(w, r, http.StatusUnprocessableEntity, "storage_id must be an S3 storage target")
			return
		}
	}
	if s.Engine == nil {
		if err := req.Normalize(); err != nil {
			s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
			return
		}
		n, _ := s.Store.CountTimelapseFrames(r.Context(), t.ID, req.From, req.To)
		if n == 0 {
			s.fail(w, r, http.StatusUnprocessableEntity, "no frames in that range")
			return
		}
		s.fail(w, r, http.StatusServiceUnavailable, "media engine unavailable")
		return
	}
	x, err := s.Engine.CreateTimelapseExport(r.Context(), t, req)
	if err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.audit(r, "timelapse.export", "timelapse", t.ID, map[string]any{"export_id": x.ID, "frames": x.Frames})
	writeJSON(w, http.StatusAccepted, x)
}

func (s *Server) listExports(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListTimelapseExports(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "export")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Server) downloadExport(w http.ResponseWriter, r *http.Request) {
	x, err := s.Store.GetTimelapseExport(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "export")
		return
	}
	if x.Status != "ready" {
		s.fail(w, r, http.StatusConflict, "the export is "+x.Status)
		return
	}
	var req engine.ExportRequest
	_ = json.Unmarshal(x.Settings, &req)
	name := "timelapse"
	if t, err := s.Store.GetTimelapse(r.Context(), x.TimelapseID); err == nil {
		name = t.Name
	}
	file := safeName(name) + "-" + time.UnixMilli(x.CreatedAt).UTC().Format("20060102-150405") + "." + req.Format
	s.serveStored(w, r, x.LocalPath, x.StorageID, x.ObjectKey, file)
}

func (s *Server) deleteExport(w http.ResponseWriter, r *http.Request) {
	x, err := s.Store.GetTimelapseExport(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "export")
		return
	}
	if x.Status == "processing" {
		s.fail(w, r, http.StatusConflict, "the export is still running")
		return
	}
	if err := s.Store.DeleteTimelapseExport(r.Context(), x.ID); err != nil {
		s.storeErr(w, r, err, "export")
		return
	}
	if x.LocalPath != "" {
		os.Remove(x.LocalPath)
	}
	s.audit(r, "timelapse.export_delete", "timelapse_export", x.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "timelapse"
	}
	return b.String()
}
