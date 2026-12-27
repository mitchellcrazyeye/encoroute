package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"signalmedia.live/encoroute/internal/auth"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/store"
)

// Clip desks: a link (/desk/{key}) that lets people without an account, such as a social team,
// watch one input's live DVR window and cut clips from it. The key is random and only its SHA-256
// is looked up; an encrypted copy lets the dashboard show the link again. Deleting the desk
// revokes the link. Desk clips stay on this server and are listed on the desk.

const deskClipsPerHour = 60

func deskKeyHash(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

func deskAAD(id string) string { return "clip-desk:" + id }

func (s *Server) deskURL(d *store.ClipDesk) string {
	key, err := s.Box.OpenString(d.KeyEnc, deskAAD(d.ID))
	if err != nil || s.Engine == nil {
		return ""
	}
	return s.Engine.Config().PublicURL + "/desk/" + key
}

type deskView struct {
	*store.ClipDesk
	URL     string `json:"url"`
	Expired bool   `json:"expired"`
}

func (s *Server) deskView(d *store.ClipDesk) deskView {
	return deskView{ClipDesk: d, URL: s.deskURL(d), Expired: d.ExpiresAt > 0 && d.ExpiresAt < time.Now().UnixMilli()}
}

// GET /inputs/{id}/desks
func (s *Server) listDesks(w http.ResponseWriter, r *http.Request) {
	ds, err := s.Store.ListDesks(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]deskView, 0, len(ds))
	for _, d := range ds {
		out = append(out, s.deskView(d))
	}
	writeJSON(w, http.StatusOK, List[deskView]{Data: out})
}

// POST /inputs/{id}/desks
func (s *Server) createDesk(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name         string `json:"name"`
		ExpiresInS   int    `json:"expires_in_s"` // 0 = until revoked
		AllowArchive bool   `json:"allow_archive"`
		AllowPrecise bool   `json:"allow_precise"`
		MaxClipS     int    `json:"max_clip_s"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.MaxClipS == 0 {
		req.MaxClipS = 180
	}
	switch {
	case req.Name == "" || len(req.Name) > 80:
		s.fail(w, r, http.StatusUnprocessableEntity, "name is required (max 80 characters)")
		return
	case req.MaxClipS < 5 || req.MaxClipS > 3600:
		s.fail(w, r, http.StatusUnprocessableEntity, "max_clip_s must be 5–3600")
		return
	case req.ExpiresInS < 0 || req.ExpiresInS > 366*86400:
		s.fail(w, r, http.StatusUnprocessableEntity, "expires_in_s must be 0 (until revoked) up to a year")
		return
	}
	inputID := chi.URLParam(r, "id")
	in, err := s.Store.GetInput(r.Context(), inputID)
	if err != nil {
		s.storeErr(w, r, err, "input")
		return
	}
	if !in.DVREnabled {
		s.fail(w, r, http.StatusConflict, "turn on the rolling DVR buffer for this input first: the desk clips from it")
		return
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		s.internal(w, r, err)
		return
	}
	key := base64.RawURLEncoding.EncodeToString(raw)
	d := &store.ClipDesk{ID: ids.New(), InputID: inputID, Name: req.Name, KeyHash: deskKeyHash(key),
		AllowArchive: req.AllowArchive, AllowPrecise: req.AllowPrecise, MaxClipS: req.MaxClipS}
	d.KeyEnc = s.Box.SealString(key, deskAAD(d.ID))
	if req.ExpiresInS > 0 {
		d.ExpiresAt = time.Now().Add(time.Duration(req.ExpiresInS) * time.Second).UnixMilli()
	}
	if p := auth.PrincipalFrom(r.Context()); p != nil {
		d.CreatedBy = p.ID
	}
	if err := s.Store.CreateDesk(r.Context(), d); err != nil {
		s.storeErr(w, r, err, "input")
		return
	}
	s.audit(r, "clip_desk.create", "clip_desk", d.ID, map[string]any{"input_id": inputID, "name": d.Name})
	writeJSON(w, http.StatusCreated, s.deskView(d))
}

// DELETE /desks/{id} revokes the link. Clips made with it are kept.
func (s *Server) deleteDesk(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteDesk(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "clip desk")
		return
	}
	s.audit(r, "clip_desk.delete", "clip_desk", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

// PATCH /clips/{id} renames a clip.
func (s *Server) renameClip(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title string `json:"title"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	title := strings.TrimSpace(req.Title)
	if len(title) > 120 {
		s.fail(w, r, http.StatusUnprocessableEntity, "title is at most 120 characters")
		return
	}
	id := chi.URLParam(r, "id")
	if err := s.Store.SetClipTitle(r.Context(), id, title); err != nil {
		s.storeErr(w, r, err, "clip")
		return
	}
	c, _ := s.Store.GetClip(r.Context(), id)
	writeJSON(w, http.StatusOK, c)
}

// ── the public desk ─────────────────────────────────────────────────────────

// desk resolves the key in the URL. Unknown, revoked and expired links all look the same.
func (s *Server) desk(w http.ResponseWriter, r *http.Request) (*store.ClipDesk, bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex")
	d, err := s.Store.DeskByKeyHash(r.Context(), deskKeyHash(chi.URLParam(r, "key")))
	if err != nil || s.Engine == nil || (d.ExpiresAt > 0 && d.ExpiresAt < time.Now().UnixMilli()) {
		s.fail(w, r, http.StatusNotFound, "This clip desk link isn't valid. It may have expired or been revoked.")
		return nil, false
	}
	return d, true
}

// GET /public/desks/{key}: the desk's settings, the input's state and signed playlist URLs.
func (s *Server) publicDesk(w http.ResponseWriter, r *http.Request) {
	d, ok := s.desk(w, r)
	if !ok {
		return
	}
	go s.Store.TouchDesk(context.Background(), d.ID)
	rt := s.Engine.Input(d.InputID)
	in, err := s.Store.GetInput(r.Context(), d.InputID)
	if rt == nil || err != nil {
		s.fail(w, r, http.StatusNotFound, "this clip desk's input no longer exists")
		return
	}
	st := rt.Status()
	base := s.Engine.Config().PublicURL + "/hls/" + d.InputID
	out := map[string]any{"name": d.Name, "input_name": in.Name, "live": st.Live, "since": st.Since,
		"max_clip_s": d.MaxClipS, "allow_archive": d.AllowArchive, "allow_precise": d.AllowPrecise, "expires_at": d.ExpiresAt}
	if st.DVR != nil && st.DVR.Running {
		tok, exp := s.Engine.DVRToken(d.InputID, 12*time.Hour)
		out["dvr"] = map[string]any{"oldest_at": st.DVR.OldestAt, "newest_at": st.DVR.NewestAt, "window_s": st.DVR.WindowS,
			"playlist_url": base + "/dvr.m3u8?token=" + tok, "token_expires_at": exp.UnixMilli()}
	}
	if d.AllowArchive {
		if sum, err := s.Store.DVRArchiveSummary(r.Context(), d.InputID, 5000); err == nil && sum.Chunks > 0 {
			tok, _ := s.Engine.DVRArchiveToken(d.InputID, 12*time.Hour)
			out["archive"] = map[string]any{"spans": sum.Spans, "playlist_url": base + "/archive.m3u8?token=" + tok}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /public/desks/{key}/clips: the clips made with this desk.
func (s *Server) publicDeskClips(w http.ResponseWriter, r *http.Request) {
	d, ok := s.desk(w, r)
	if !ok {
		return
	}
	cs, err := s.Store.ListDeskClips(r.Context(), d.ID, 200)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, List[*store.Clip]{Data: cs})
}

// POST /public/desks/{key}/clips: cut a clip. The range is start_at–end_at (unix ms) or the last
// `seconds`. It must fit the desk's length limit and, unless the desk may use the archive, the
// live window.
func (s *Server) publicDeskClip(w http.ResponseWriter, r *http.Request) {
	d, ok := s.desk(w, r)
	if !ok {
		return
	}
	var req struct {
		StartAt int64  `json:"start_at"`
		EndAt   int64  `json:"end_at"`
		Seconds int    `json:"seconds"`
		Title   string `json:"title"`
		Precise bool   `json:"precise"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	now := time.Now().UnixMilli()
	if req.EndAt == 0 && req.Seconds > 0 {
		req.EndAt, req.StartAt = now, now-int64(req.Seconds)*1000
	}
	title := strings.TrimSpace(req.Title)
	switch {
	case req.EndAt <= req.StartAt || req.StartAt <= 0:
		s.fail(w, r, http.StatusUnprocessableEntity, "mark an in and an out point")
		return
	case req.EndAt-req.StartAt > int64(d.MaxClipS)*1000:
		s.fail(w, r, http.StatusUnprocessableEntity, "clips from this desk can be up to "+strconv.Itoa(d.MaxClipS)+" seconds")
		return
	case len(title) > 120:
		s.fail(w, r, http.StatusUnprocessableEntity, "the title is at most 120 characters")
		return
	case req.Precise && !d.AllowPrecise:
		s.fail(w, r, http.StatusUnprocessableEntity, "frame-accurate clips are not enabled for this desk")
		return
	}
	if !d.AllowArchive {
		rt := s.Engine.Input(d.InputID)
		var oldest int64
		if rt != nil {
			if st := rt.Status(); st.DVR != nil {
				oldest = st.DVR.OldestAt
			}
		}
		if oldest == 0 || req.StartAt < oldest-2000 {
			s.fail(w, r, http.StatusUnprocessableEntity, "that moment is no longer in the live window")
			return
		}
	}
	n, err := s.Store.CountDeskClipsSince(r.Context(), d.ID, now-3600_000)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if n >= deskClipsPerHour {
		s.fail(w, r, http.StatusTooManyRequests, "this desk has made "+strconv.Itoa(n)+" clips in the last hour: try again later")
		return
	}
	c, err := s.Engine.CreateClip(r.Context(), d.InputID, engine.ClipRequest{
		StartAt: req.StartAt, EndAt: req.EndAt, Seconds: int((req.EndAt - req.StartAt + 999) / 1000),
		EndOffset: int(max(0, now-req.EndAt) / 1000), Precise: req.Precise, Destination: "local",
		Title: title, DeskID: d.ID, RequestedBy: "desk:" + d.ID})
	if err != nil {
		if errors.Is(err, engine.ErrNoDVR) {
			s.fail(w, r, http.StatusConflict, "the DVR buffer is off for this input")
			return
		}
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.audit(r, "clip.create", "clip", c.ID, map[string]any{"input_id": d.InputID, "seconds": c.Seconds, "desk_id": d.ID})
	writeJSON(w, http.StatusAccepted, c)
}

func (s *Server) deskClip(w http.ResponseWriter, r *http.Request) (*store.Clip, bool) {
	d, ok := s.desk(w, r)
	if !ok {
		return nil, false
	}
	c, err := s.Store.GetClip(r.Context(), chi.URLParam(r, "clip"))
	if err != nil || c.DeskID != d.ID {
		s.fail(w, r, http.StatusNotFound, "clip not found")
		return nil, false
	}
	return c, true
}

// PATCH /public/desks/{key}/clips/{clip}: rename a desk clip.
func (s *Server) publicDeskRename(w http.ResponseWriter, r *http.Request) {
	c, ok := s.deskClip(w, r)
	if !ok {
		return
	}
	var req struct {
		Title string `json:"title"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	title := strings.TrimSpace(req.Title)
	if len(title) > 120 {
		s.fail(w, r, http.StatusUnprocessableEntity, "the title is at most 120 characters")
		return
	}
	if err := s.Store.SetClipTitle(r.Context(), c.ID, title); err != nil {
		s.internal(w, r, err)
		return
	}
	c.Title = title
	writeJSON(w, http.StatusOK, c)
}

// GET /public/desks/{key}/clips/{clip}/file: the MP4, inline for previews or ?download=1.
func (s *Server) publicDeskFile(w http.ResponseWriter, r *http.Request) {
	c, ok := s.deskClip(w, r)
	if !ok {
		return
	}
	if c.Status != "ready" || c.LocalPath == "" {
		s.fail(w, r, http.StatusConflict, "the clip is "+c.Status)
		return
	}
	if _, err := os.Stat(c.LocalPath); err != nil {
		s.fail(w, r, http.StatusGone, "the clip file is no longer on the server")
		return
	}
	name := slugify(c.Title)
	if name == "" {
		name = "clip"
	}
	name += "-" + time.UnixMilli(c.RangeStartAt).UTC().Format("20060102-150405") + ".mp4"
	disp := "inline"
	if r.URL.Query().Get("download") == "1" {
		disp = "attachment"
	}
	w.Header().Set("Content-Disposition", disp+`; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, c.LocalPath)
}
