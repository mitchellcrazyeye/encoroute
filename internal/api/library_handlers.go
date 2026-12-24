package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/store"
)

// maxMediaUpload caps one library upload.
const maxMediaUpload = 4 << 30

type mediaUse struct {
	InputID string `json:"input_id"`
	Name    string `json:"name"`
}

type mediaView struct {
	*store.MediaItem
	Progress *float64   `json:"progress,omitempty"` // 0–1 while processing
	FileURL  string     `json:"file_url,omitempty"`
	ThumbURL string     `json:"thumb_url,omitempty"`
	UsedBy   []mediaUse `json:"used_by"`
}

func (s *Server) mediaView(m *store.MediaItem, uses map[string][]mediaUse) mediaView {
	v := mediaView{MediaItem: m, UsedBy: uses[m.ID]}
	if v.UsedBy == nil {
		v.UsedBy = []mediaUse{}
	}
	if s.Engine == nil {
		return v
	}
	if p, ok := s.Engine.MediaProgress(m.ID); ok && m.Status == "processing" {
		v.Progress = &p
	}
	if m.Status == "ready" {
		tok, _ := s.Engine.PlaybackToken("media:"+m.ID, 12*time.Hour)
		v.FileURL = "/api/v1/public/media/" + m.ID + "/file?token=" + tok
		if s.Engine.MediaThumb(m) != "" {
			v.ThumbURL = "/api/v1/public/media/" + m.ID + "/thumb?token=" + tok
		}
	}
	return v
}

// mediaUses maps media ids to the file inputs whose playlists hold them.
func (s *Server) mediaUses(r *http.Request) (map[string][]mediaUse, error) {
	ins, err := s.Store.ListInputs(r.Context())
	if err != nil {
		return nil, err
	}
	out := map[string][]mediaUse{}
	for _, in := range ins {
		if in.Mode != "file" {
			continue
		}
		var o struct {
			Items []string `json:"items"`
		}
		_ = json.Unmarshal(in.MediaOptions, &o)
		seen := map[string]bool{}
		for _, id := range o.Items {
			if !seen[id] {
				seen[id] = true
				out[id] = append(out[id], mediaUse{InputID: in.ID, Name: in.Name})
			}
		}
	}
	return out, nil
}

func (s *Server) listMedia(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.ListMedia(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	uses, err := s.mediaUses(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]mediaView, 0, len(items))
	var total int64
	for _, m := range items {
		out = append(out, s.mediaView(m, uses))
		total += m.Bytes
	}
	resp := map[string]any{"data": out, "bytes": total}
	if s.Engine != nil {
		if free := diskFree(s.Engine.Config().DataDir); free >= 0 {
			resp["disk_free"] = free
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getMedia(w http.ResponseWriter, r *http.Request) {
	m, err := s.Store.GetMedia(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "media item")
		return
	}
	uses, err := s.mediaUses(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.mediaView(m, uses))
}

var mediaExts = map[string]bool{
	".mp4": true, ".m4v": true, ".mov": true, ".mkv": true, ".webm": true, ".avi": true, ".ts": true, ".mts": true,
	".m2ts": true, ".flv": true, ".mpg": true, ".mpeg": true, ".wmv": true,
	".mp3": true, ".m4a": true, ".aac": true, ".wav": true, ".flac": true, ".ogg": true, ".opus": true, ".oga": true,
	".wma": true, ".aif": true, ".aiff": true,
}

// uploadMedia accepts multipart/form-data with a file field (streamed to disk, up to 4 GB) and
// optional name and level (original | normalize | background) fields sent before the file.
func (s *Server) uploadMedia(w http.ResponseWriter, r *http.Request) {
	if s.Engine == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "media engine not running")
		return
	}
	if r.ContentLength > maxMediaUpload {
		s.fail(w, r, http.StatusRequestEntityTooLarge, "files can be up to 4 GB")
		return
	}
	if free := diskFree(s.Engine.Config().DataDir); free >= 0 && r.ContentLength > 0 && free < 2*r.ContentLength+(512<<20) {
		s.fail(w, r, http.StatusInsufficientStorage, "not enough disk space on the server to prepare this file")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMediaUpload+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "send multipart/form-data with a file field")
		return
	}
	m := &store.MediaItem{ID: ids.New(), Status: "processing", Level: "original", Kind: "video"}
	if err := os.MkdirAll(s.Engine.MediaIncomingDir(), 0o755); err != nil {
		s.internal(w, r, err)
		return
	}
	upload := filepath.Join(s.Engine.MediaIncomingDir(), m.ID)
	got := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			_ = os.Remove(upload)
			s.fail(w, r, http.StatusBadRequest, "upload interrupted: "+err.Error())
			return
		}
		switch part.FormName() {
		case "name":
			b, _ := io.ReadAll(io.LimitReader(part, 1024))
			m.Name = strings.TrimSpace(string(b))
		case "level":
			b, _ := io.ReadAll(io.LimitReader(part, 64))
			m.Level = strings.TrimSpace(string(b))
		case "file":
			if got {
				continue
			}
			m.OriginalName = filepath.Base(part.FileName())
			if !mediaExts[strings.ToLower(filepath.Ext(m.OriginalName))] {
				s.fail(w, r, http.StatusUnprocessableEntity, "upload a video or audio file (mp4, mov, mkv, webm, mp3, m4a, wav, flac, ogg, ...)")
				return
			}
			f, err := os.Create(upload)
			if err != nil {
				s.internal(w, r, err)
				return
			}
			n, err := io.Copy(f, part)
			f.Close()
			if err != nil {
				_ = os.Remove(upload)
				var mbe *http.MaxBytesError
				if errors.As(err, &mbe) {
					s.fail(w, r, http.StatusRequestEntityTooLarge, "files can be up to 4 GB")
					return
				}
				s.fail(w, r, http.StatusBadRequest, "upload interrupted: "+err.Error())
				return
			}
			m.OriginalBytes, got = n, true
		}
		part.Close()
	}
	if !got || m.OriginalBytes == 0 {
		_ = os.Remove(upload)
		s.fail(w, r, http.StatusUnprocessableEntity, "file is required")
		return
	}
	switch m.Level {
	case "original", "normalize", "background":
	default:
		_ = os.Remove(upload)
		s.fail(w, r, http.StatusUnprocessableEntity, "level must be original, normalize or background")
		return
	}
	if m.Name == "" {
		m.Name = strings.TrimSuffix(m.OriginalName, filepath.Ext(m.OriginalName))
	}
	if len(m.Name) > 200 {
		m.Name = m.Name[:200]
	}
	if isAudioExt(m.OriginalName) {
		m.Kind = "audio"
	}
	if err := s.Store.SaveMedia(r.Context(), m, true); err != nil {
		_ = os.Remove(upload)
		s.internal(w, r, err)
		return
	}
	s.Engine.PrepareMedia(m, upload)
	writeJSON(w, http.StatusCreated, s.mediaView(m, nil))
}

func isAudioExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp3", ".m4a", ".aac", ".wav", ".flac", ".ogg", ".opus", ".oga", ".wma", ".aif", ".aiff":
		return true
	}
	return false
}

func (s *Server) updateMedia(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name *string `json:"name"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	m, err := s.Store.GetMedia(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "media item")
		return
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" || len(n) > 200 {
			s.fail(w, r, http.StatusUnprocessableEntity, "name must be 1–200 characters")
			return
		}
		m.Name = n
	}
	if err := s.Store.SaveMedia(r.Context(), m, false); err != nil {
		s.storeErr(w, r, err, "media item")
		return
	}
	uses, _ := s.mediaUses(r)
	writeJSON(w, http.StatusOK, s.mediaView(m, uses))
}

// deleteMedia refuses while a file input's playlist holds the item (remove it there first).
func (s *Server) deleteMedia(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := s.Store.GetMedia(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "media item")
		return
	}
	uses, err := s.mediaUses(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if u := uses[id]; len(u) > 0 {
		names := make([]string, len(u))
		for i, x := range u {
			names[i] = x.Name
		}
		s.fail(w, r, http.StatusConflict, "in use by "+strings.Join(names, ", ")+": remove it from those playlists first")
		return
	}
	if err := s.Store.DeleteMedia(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "media item")
		return
	}
	if s.Engine != nil {
		s.Engine.RemoveMediaFiles(id)
	}
	w.WriteHeader(http.StatusNoContent)
}

// mediaFile serves a prepared file (with range requests, for the dashboard's preview player).
func (s *Server) mediaFile(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if s.Engine == nil || !s.Engine.CheckToken("media:"+id, r.URL.Query().Get("token")) {
		s.fail(w, r, http.StatusUnauthorized, "missing or invalid token")
		return
	}
	m, err := s.Store.GetMedia(r.Context(), id)
	if err != nil {
		s.storeErr(w, r, err, "media item")
		return
	}
	p := s.Engine.MediaFile(m)
	if chi.URLParam(r, "what") == "thumb" {
		p = s.Engine.MediaThumb(m)
	}
	if p == "" {
		s.fail(w, r, http.StatusNotFound, "file not ready")
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+safeName(m.Name)+filepath.Ext(p)+`"`)
	}
	http.ServeFile(w, r, p)
}

// mediaControl skips to the next file or restarts a file input's playlist.
func (s *Server) mediaControl(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command string `json:"command"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	if req.Command != "next" && req.Command != "restart" {
		s.fail(w, r, http.StatusUnprocessableEntity, "command must be next or restart")
		return
	}
	in, err := s.Store.GetInput(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "input")
		return
	}
	if in.Mode != "file" {
		s.fail(w, r, http.StatusConflict, "only file inputs have a playlist")
		return
	}
	if s.Engine == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "media engine not running")
		return
	}
	if err := s.Engine.MediaControl(in.ID, req.Command); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, "command must be next or restart")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "playing": s.Engine.PlayStatus(in.ID)})
}

// validateMediaOptions checks a file input's playlist against the library.
func (s *Server) validateMediaOptions(ctx context.Context, raw json.RawMessage) error {
	o, err := engine.ParseMediaOptions(raw)
	if err != nil {
		return err
	}
	for _, id := range o.Items {
		m, err := s.Store.GetMedia(ctx, id)
		if err != nil {
			return errors.New("media item " + id + " does not exist")
		}
		if m.Status == "failed" {
			return errors.New(m.Name + " failed to prepare: remove it from the playlist")
		}
	}
	return nil
}
