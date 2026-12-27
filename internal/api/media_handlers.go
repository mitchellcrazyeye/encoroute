package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/store"
)

// reconcile applies DB changes to the media engine (no-op when the engine is not running,
// as in API unit tests).
func (s *Server) reconcile(ctx context.Context) {
	if s.Engine == nil {
		return
	}
	if err := s.Engine.Reconcile(context.WithoutCancel(ctx)); err != nil {
		s.Log.Error("reconcile failed", "err", err)
	}
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func slugify(name string) string {
	b := strings.Builder{}
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	if s == "" {
		s = "input"
	}
	return s
}

func validJSON(raw json.RawMessage) bool {
	return len(raw) == 0 || json.Valid(raw)
}

// ── inputs ──────────────────────────────────────────────────────────────────

type inputView struct {
	*store.Input
	HasSecret bool               `json:"has_source_secret"`
	StreamKey string             `json:"stream_key,omitempty"` // only right after create / rotate
	Ingest    []engine.IngestURL `json:"ingest,omitempty"`
	Status    *engine.Stats      `json:"status,omitempty"`
}

func (s *Server) inputView(in *store.Input, key string) inputView {
	v := inputView{Input: in, HasSecret: len(in.SourceSecretEnc) > 0, StreamKey: key}
	if s.Engine != nil {
		v.Ingest = s.Engine.IngestURLs(in, key)
		if rt := s.Engine.Input(in.ID); rt != nil {
			st := rt.Status()
			v.Status = &st
		}
	}
	return v
}

type inputRequest struct {
	Name                   *string         `json:"name"`
	Slug                   *string         `json:"slug"`
	Mode                   *string         `json:"mode"`
	Protocol               *string         `json:"protocol"`
	SourceURL              *string         `json:"source_url"`
	SRTMode                *string         `json:"srt_mode"`
	SRTLatencyMS           *int            `json:"srt_latency_ms"`
	TestOptions            json.RawMessage `json:"test_options"`
	MediaOptions           json.RawMessage `json:"media_options"`
	Enabled                *bool           `json:"enabled"`
	OnDemand               *bool           `json:"on_demand"`
	OnDemandStartTimeoutMS *int            `json:"on_demand_start_timeout_ms"`
	OnDemandCloseAfterMS   *int            `json:"on_demand_close_after_ms"`
	BackupInputID          *string         `json:"backup_input_id"`
	SlateID                *string         `json:"slate_id"`
	FailoverEnabled        *bool           `json:"failover_enabled"`
	FailoverTimeoutMS      *int            `json:"failover_timeout_ms"`
	RestoreAfterMS         *int            `json:"restore_after_ms"`
	DVREnabled             *bool           `json:"dvr_enabled"`
	DVRWindowS             *int            `json:"dvr_window_s"`
	RecordEnabled          *bool           `json:"record_enabled"`
	RecordFormat           *string         `json:"record_format"`
	RecordRotate           *string         `json:"record_rotate"`
	RecordStorageID        *string         `json:"record_storage_id"`
	RecordDeleteLocal      *bool           `json:"record_delete_local"`
	DVRArchiveStorageID    *string         `json:"dvr_archive_storage_id"`
	DVRArchiveKeepS        *int            `json:"dvr_archive_keep_s"`
	Tags                   []string        `json:"tags"`
	UIPosition             json.RawMessage `json:"ui_position"`
}

var pullSchemes = map[string][]string{
	"rtmp": {"rtmp"}, "rtmps": {"rtmps"}, "rtsp": {"rtsp"}, "rtsps": {"rtsps"}, "srt": {"srt"},
	"hls": {"http", "https"}, "llhls": {"http", "https"},
}

// applyInput merges req into in and validates. It reports whether a stream key must be generated.
func (s *Server) applyInput(in *store.Input, req inputRequest, create bool) error {
	if req.Name != nil {
		in.Name = strings.TrimSpace(*req.Name)
	}
	if req.Slug != nil {
		in.Slug = strings.TrimSpace(*req.Slug)
	}
	if req.Mode != nil {
		in.Mode = *req.Mode
	}
	if req.Protocol != nil {
		in.Protocol = strings.ToLower(*req.Protocol)
	}
	if req.SRTMode != nil {
		in.SRTMode = *req.SRTMode
	}
	if req.SRTLatencyMS != nil {
		in.SRTLatencyMS = *req.SRTLatencyMS
	}
	if req.MediaOptions != nil {
		in.MediaOptions = req.MediaOptions
	}
	if req.TestOptions != nil {
		in.TestOptions = req.TestOptions
	}
	if req.Enabled != nil {
		in.Enabled = *req.Enabled
	}
	if req.OnDemand != nil {
		in.OnDemand = *req.OnDemand
	}
	if req.OnDemandStartTimeoutMS != nil {
		in.OnDemandStartTimeoutMS = *req.OnDemandStartTimeoutMS
	}
	if req.OnDemandCloseAfterMS != nil {
		in.OnDemandCloseAfterMS = *req.OnDemandCloseAfterMS
	}
	if req.Tags != nil {
		in.Tags = req.Tags
	}
	if req.UIPosition != nil {
		in.UIPosition = req.UIPosition
	}
	setStr := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	setStr(&in.BackupInputID, req.BackupInputID)
	setStr(&in.SlateID, req.SlateID)
	if req.FailoverEnabled != nil {
		in.FailoverEnabled = *req.FailoverEnabled
	}
	setStr(&in.RecordFormat, req.RecordFormat)
	setStr(&in.RecordRotate, req.RecordRotate)
	setStr(&in.RecordStorageID, req.RecordStorageID)
	setStr(&in.DVRArchiveStorageID, req.DVRArchiveStorageID)
	if req.DVRArchiveKeepS != nil {
		in.DVRArchiveKeepS = *req.DVRArchiveKeepS
	}
	for _, p := range []struct {
		dst *int
		v   *int
	}{{&in.FailoverTimeoutMS, req.FailoverTimeoutMS}, {&in.RestoreAfterMS, req.RestoreAfterMS}, {&in.DVRWindowS, req.DVRWindowS}} {
		if p.v != nil {
			*p.dst = *p.v
		}
	}
	for _, p := range []struct {
		dst *bool
		v   *bool
	}{{&in.DVREnabled, req.DVREnabled}, {&in.RecordEnabled, req.RecordEnabled}, {&in.RecordDeleteLocal, req.RecordDeleteLocal}} {
		if p.v != nil {
			*p.dst = *p.v
		}
	}
	if in.FailoverTimeoutMS < 300 || in.FailoverTimeoutMS > 60000 {
		return errors.New("failover_timeout_ms must be 300–60000")
	}
	if in.RestoreAfterMS < 0 || in.RestoreAfterMS > 600000 {
		return errors.New("restore_after_ms must be 0–600000")
	}
	if in.DVRWindowS < 60 || in.DVRWindowS > 7*24*3600 {
		return errors.New("dvr_window_s must be 60–604800")
	}
	if in.DVRArchiveKeepS != 0 && (in.DVRArchiveKeepS <= in.DVRWindowS || in.DVRArchiveKeepS > 10*365*24*3600) {
		return errors.New("dvr_archive_keep_s must be 0 (keep until deleted) or longer than dvr_window_s, up to 10 years")
	}
	if in.RecordFormat != "fmp4" && in.RecordFormat != "mkv" {
		return errors.New("record_format must be fmp4 or mkv")
	}
	if in.RecordRotate != "session" && in.RecordRotate != "hourly" && in.RecordRotate != "size" {
		return errors.New("record_rotate must be session, hourly or size")
	}
	if in.BackupInputID == in.ID && in.ID != "" {
		return errors.New("an input cannot be its own backup")
	}
	if in.Name == "" || len(in.Name) > 100 {
		return errors.New("name is required (max 100 characters)")
	}
	if in.Slug == "" {
		in.Slug = slugify(in.Name)
	}
	if !slugRe.MatchString(in.Slug) {
		return errors.New("slug must be lowercase letters, digits and dashes (max 63)")
	}
	if !validJSON(in.TestOptions) || !validJSON(in.UIPosition) {
		return errors.New("test_options and ui_position must be JSON")
	}
	if in.OnDemandStartTimeoutMS < 1000 || in.OnDemandStartTimeoutMS > 120000 {
		return errors.New("on_demand_start_timeout_ms must be 1000–120000")
	}
	if in.OnDemandCloseAfterMS < 0 || in.OnDemandCloseAfterMS > 3600000 {
		return errors.New("on_demand_close_after_ms must be 0–3600000")
	}
	if in.SRTLatencyMS < 0 || in.SRTLatencyMS > 10000 {
		return errors.New("srt_latency_ms must be 0–10000")
	}
	switch in.SRTMode {
	case "", "caller", "listener":
	case "rendezvous":
		return errors.New("SRT rendezvous mode is not supported yet")
	default:
		return errors.New("srt_mode must be caller or listener")
	}

	switch in.Mode {
	case "push":
		if in.Protocol == "" {
			in.Protocol = "rtmp"
		}
		switch in.Protocol {
		case "rtmp", "rtmps", "srt", "rtsp", "rtsps", "whip":
		default:
			return errors.New("push protocol must be rtmp, rtmps, srt, rtsp, rtsps or whip")
		}
		in.SourceURL, in.SourceSecretEnc, in.TestOptions = "", nil, nil
	case "pull":
		schemes, ok := pullSchemes[in.Protocol]
		if !ok {
			return errors.New("pull protocol must be rtmp, rtmps, rtsp, rtsps, srt, hls or llhls")
		}
		if req.SourceURL != nil {
			raw := strings.TrimSpace(*req.SourceURL)
			u, err := url.Parse(raw)
			if err != nil || u.Host == "" {
				return errors.New("source_url must be an absolute URL")
			}
			match := false
			for _, sc := range schemes {
				match = match || u.Scheme == sc
			}
			if !match {
				return errors.New("source_url scheme must be " + strings.Join(schemes, " or ") + " for " + in.Protocol)
			}
			// Credentials (user:pass, ?passphrase=, ?streamid=, tokens) are sealed; the stored URL is redacted.
			if u.User != nil || u.RawQuery != "" {
				in.SourceSecretEnc = s.Box.SealString(raw, engine.SourceAAD(in.ID))
				u.User, u.RawQuery = nil, ""
			} else {
				in.SourceSecretEnc = nil
			}
			in.SourceURL = u.String()
		}
		if in.SourceURL == "" {
			return errors.New("source_url is required for pull inputs")
		}
		in.TestOptions = nil
	case "test":
		in.Protocol = "test"
		if req.SourceURL != nil {
			in.SourceURL = strings.TrimSpace(*req.SourceURL)
		}
		if in.SourceURL == "" {
			in.SourceURL = "test://1080p30"
		}
		in.SourceSecretEnc = nil
		if _, err := engine.ParseTestURL(in.SourceURL, in.TestOptions); err != nil {
			return err
		}
	case "file":
		in.Protocol = "file"
		in.SourceURL, in.SourceSecretEnc, in.TestOptions = "", nil, nil
		if !validJSON(in.MediaOptions) {
			return errors.New("media_options must be JSON")
		}
		if _, err := engine.ParseMediaOptions(in.MediaOptions); err != nil {
			return err
		}
	default:
		return errors.New("mode must be push, pull, test or file")
	}
	if in.Mode != "file" {
		in.MediaOptions = nil
	}
	if in.Mode != "push" {
		in.StreamKeyHash, in.StreamKeyPrefix = nil, ""
	}
	return nil
}

func (s *Server) listInputs(w http.ResponseWriter, r *http.Request) {
	ins, err := s.Store.ListInputs(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]inputView, 0, len(ins))
	for _, in := range ins {
		out = append(out, s.inputView(in, ""))
	}
	writeJSON(w, http.StatusOK, List[inputView]{Data: out})
}

func (s *Server) getInput(w http.ResponseWriter, r *http.Request) {
	in, err := s.Store.GetInput(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "input")
		return
	}
	writeJSON(w, http.StatusOK, s.inputView(in, ""))
}

func (s *Server) createInput(w http.ResponseWriter, r *http.Request) {
	var req inputRequest
	if !s.decode(w, r, &req) {
		return
	}
	in := &store.Input{ID: ids.New(), Enabled: true, FailoverEnabled: true, OnDemandStartTimeoutMS: 10000, OnDemandCloseAfterMS: 10000, Tags: []string{},
		FailoverTimeoutMS: 1500, RestoreAfterMS: 3000, DVRWindowS: 7200, RecordFormat: "fmp4", RecordRotate: "session"}
	if err := s.applyInput(in, req, true); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.checkInputRefs(r.Context(), in); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	key := ""
	if in.Mode == "push" {
		key, in.StreamKeyPrefix, in.StreamKeyHash = engine.GenerateStreamKey()
	}
	if err := s.Store.SaveInput(r.Context(), in, true); err != nil {
		s.storeErr(w, r, err, "input (slug)")
		return
	}
	s.audit(r, "input.create", "input", in.ID, map[string]any{"name": in.Name, "mode": in.Mode, "protocol": in.Protocol})
	s.reconcile(r.Context())
	writeJSON(w, http.StatusCreated, s.inputView(in, key))
}

func (s *Server) updateInput(w http.ResponseWriter, r *http.Request) {
	var req inputRequest
	if !s.decode(w, r, &req) {
		return
	}
	in, err := s.Store.GetInput(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "input")
		return
	}
	wasPush := in.Mode == "push"
	keep := in.DVRArchiveKeepS
	if err := s.applyInput(in, req, false); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.checkInputRefs(r.Context(), in); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	key := ""
	if in.Mode == "push" && !wasPush {
		key, in.StreamKeyPrefix, in.StreamKeyHash = engine.GenerateStreamKey()
	}
	if err := s.Store.SaveInput(r.Context(), in, false); err != nil {
		s.storeErr(w, r, err, "input (slug)")
		return
	}
	if in.DVRArchiveKeepS != keep {
		// Retention counts from when the footage was recorded, so it applies to what is archived.
		if err := s.Store.SetDVRArchiveRetention(r.Context(), in.ID, in.DVRArchiveKeepS); err != nil {
			s.Log.Warn("dvr archive retention", "input", in.ID, "err", err)
		}
	}
	s.audit(r, "input.update", "input", in.ID, nil)
	s.reconcile(r.Context())
	writeJSON(w, http.StatusOK, s.inputView(in, key))
}

func (s *Server) deleteInput(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteInput(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "input")
		return
	}
	s.audit(r, "input.delete", "input", id, nil)
	s.reconcile(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) rotateInputKey(w http.ResponseWriter, r *http.Request) {
	in, err := s.Store.GetInput(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "input")
		return
	}
	if in.Mode != "push" {
		s.fail(w, r, http.StatusConflict, "only push inputs have stream keys")
		return
	}
	var key string
	key, in.StreamKeyPrefix, in.StreamKeyHash = engine.GenerateStreamKey()
	if err := s.Store.SaveInput(r.Context(), in, false); err != nil {
		s.internal(w, r, err)
		return
	}
	s.audit(r, "input.rotate_key", "input", in.ID, nil)
	s.reconcile(r.Context()) // disconnects the current publisher
	writeJSON(w, http.StatusOK, s.inputView(in, key))
}

// ── routes ──────────────────────────────────────────────────────────────────

type routeRequest struct {
	InputID      *string         `json:"input_id"`
	AudioInputID *string         `json:"audio_input_id"` // "" clears
	AudioMode    *string         `json:"audio_mode"`
	Name         *string         `json:"name"`
	ProfileID    *string         `json:"profile_id"`
	AudioMap     json.RawMessage `json:"audio_map"`
	Enabled      *bool           `json:"enabled"`
	UIPosition   json.RawMessage `json:"ui_position"`
}

func (s *Server) applyRoute(ctx context.Context, rt *store.Route, req routeRequest, create bool) error {
	if create && req.InputID != nil {
		rt.InputID = *req.InputID
	}
	if req.Name != nil {
		rt.Name = strings.TrimSpace(*req.Name)
	}
	if req.ProfileID != nil {
		rt.ProfileID = strings.TrimSpace(*req.ProfileID)
	}
	if req.AudioInputID != nil {
		rt.AudioInputID = strings.TrimSpace(*req.AudioInputID)
	}
	if req.AudioMode != nil {
		rt.AudioMode = *req.AudioMode
	}
	if rt.AudioMode == "" {
		rt.AudioMode = "replace"
	}
	if rt.AudioMode != "replace" && rt.AudioMode != "add" {
		return errors.New("audio_mode must be replace or add")
	}
	if rt.AudioInputID != "" {
		if rt.AudioInputID == rt.InputID {
			return errors.New("audio_input_id must be a different input")
		}
		if _, err := s.Store.GetInput(ctx, rt.AudioInputID); err != nil {
			return errors.New("audio_input_id does not exist")
		}
	}
	if req.AudioMap != nil {
		rt.AudioMap = req.AudioMap
	}
	if req.Enabled != nil {
		rt.Enabled = *req.Enabled
	}
	if req.UIPosition != nil {
		rt.UIPosition = req.UIPosition
	}
	if rt.InputID == "" {
		return errors.New("input_id is required")
	}
	if _, err := s.Store.GetInput(ctx, rt.InputID); err != nil {
		return errors.New("input_id does not exist")
	}
	var prof *store.Profile
	if rt.ProfileID != "" {
		p, err := s.Store.GetProfile(ctx, rt.ProfileID)
		if err != nil {
			return errors.New("profile_id does not exist")
		}
		prof = p
	}
	if rt.Name == "" { // name an unnamed route after what it does
		rt.Name = "Passthrough"
		if prof != nil {
			rt.Name = "Transcode: " + prof.Name
		}
	}
	if !validJSON(rt.AudioMap) || !validJSON(rt.UIPosition) {
		return errors.New("audio_map and ui_position must be JSON")
	}
	if string(rt.AudioMap) == "null" {
		rt.AudioMap = nil
	}
	if _, err := engine.ParseAudioMap(rt.AudioMap); err != nil {
		return err
	}
	return nil
}

type routeView struct {
	*store.Route
	Mode string `json:"mode"` // copy | audio (audio processed, video copied) | transcode (video encoded)
}

func routeV(rt *store.Route) routeView { return routeView{Route: rt, Mode: "copy"} }

// routeView reports whether the route encodes video, processes audio only, or copies.
func (s *Server) routeV(ctx context.Context, rt *store.Route) routeView {
	v := routeV(rt)
	if rt.ProfileID != "" {
		v.Mode = "audio"
		if p, err := s.Store.GetProfile(ctx, rt.ProfileID); err == nil {
			for _, r := range p.Renditions {
				if r.VideoCodec != "copy" {
					v.Mode = "transcode"
				}
			}
		}
	} else if len(rt.AudioMap) > 0 {
		v.Mode = "audio"
	}
	return v
}

func (s *Server) listRoutes(w http.ResponseWriter, r *http.Request) {
	rs, err := s.Store.ListRoutes(r.Context(), r.URL.Query().Get("input_id"))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]routeView, 0, len(rs))
	for _, rt := range rs {
		out = append(out, s.routeV(r.Context(), rt))
	}
	writeJSON(w, http.StatusOK, List[routeView]{Data: out})
}

func (s *Server) getRoute(w http.ResponseWriter, r *http.Request) {
	rt, err := s.Store.GetRoute(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "route")
		return
	}
	writeJSON(w, http.StatusOK, s.routeV(r.Context(), rt))
}

func (s *Server) createRoute(w http.ResponseWriter, r *http.Request) {
	var req routeRequest
	if !s.decode(w, r, &req) {
		return
	}
	rt := &store.Route{ID: ids.New(), Enabled: true}
	if err := s.applyRoute(r.Context(), rt, req, true); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveRoute(r.Context(), rt, true); err != nil {
		s.storeErr(w, r, err, "route")
		return
	}
	s.audit(r, "route.create", "route", rt.ID, map[string]any{"input_id": rt.InputID, "name": rt.Name})
	s.reconcile(r.Context())
	writeJSON(w, http.StatusCreated, s.routeV(r.Context(), rt))
}

func (s *Server) updateRoute(w http.ResponseWriter, r *http.Request) {
	var req routeRequest
	if !s.decode(w, r, &req) {
		return
	}
	rt, err := s.Store.GetRoute(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "route")
		return
	}
	if err := s.applyRoute(r.Context(), rt, req, false); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveRoute(r.Context(), rt, false); err != nil {
		s.storeErr(w, r, err, "route")
		return
	}
	s.audit(r, "route.update", "route", rt.ID, nil)
	s.reconcile(r.Context())
	writeJSON(w, http.StatusOK, s.routeV(r.Context(), rt))
}

func (s *Server) deleteRoute(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteRoute(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "route")
		return
	}
	s.audit(r, "route.delete", "route", id, nil)
	s.reconcile(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// ── outputs ─────────────────────────────────────────────────────────────────

type outputView struct {
	*store.Output
	HasStreamKey     bool                 `json:"has_stream_key"`
	StreamKeyHint    string               `json:"stream_key_hint,omitempty"` // last 4 characters, to check which key is stored
	HasSRTPassphrase bool                 `json:"has_srt_passphrase"`
	Playback         []engine.PlaybackURL `json:"playback,omitempty"`
	Status           *engine.OutputStatus `json:"status,omitempty"`
}

func (s *Server) outputView(o *store.Output) outputView {
	v := outputView{Output: o, HasStreamKey: len(o.StreamKeyEnc) > 0, HasSRTPassphrase: len(o.SRTPassphraseEnc) > 0}
	if v.HasStreamKey {
		if k, err := s.Box.OpenString(o.StreamKeyEnc, engine.StreamKeyAAD(o.ID)); err == nil && len(k) >= 8 {
			v.StreamKeyHint = "…" + k[len(k)-4:]
		}
	}
	if s.Engine != nil {
		v.Playback = s.Engine.PlaybackURLs(o, "")
		if rt := s.Engine.Output(o.ID); rt != nil {
			st := rt.Status()
			v.Status = &st
		}
	}
	return v
}

type outputRequest struct {
	RouteID       *string         `json:"route_id"`
	Name          *string         `json:"name"`
	Mode          *string         `json:"mode"`
	Protocol      *string         `json:"protocol"`
	URL           *string         `json:"url"`
	StreamKey     *string         `json:"stream_key"`
	SRTMode       *string         `json:"srt_mode"`
	SRTPassphrase *string         `json:"srt_passphrase"`
	Rendition     *string         `json:"rendition"`
	Access        *string         `json:"access"`
	Enabled       *bool           `json:"enabled"`
	ReconnectMaxS *int            `json:"reconnect_max_s"`
	UIPosition    json.RawMessage `json:"ui_position"`
}

var pushSchemes = map[string]string{"rtmp": "rtmp", "rtmps": "rtmps", "srt": "srt", "rtsp": "rtsp", "rtsps": "rtsps"}

func (s *Server) applyOutput(ctx context.Context, o *store.Output, req outputRequest, create bool) error {
	if create && req.RouteID != nil {
		o.RouteID = *req.RouteID
	}
	if req.Name != nil {
		o.Name = strings.TrimSpace(*req.Name)
	}
	if req.Rendition != nil {
		o.Rendition = strings.TrimSpace(*req.Rendition)
	}
	if req.Mode != nil {
		o.Mode = *req.Mode
	}
	if req.Protocol != nil {
		o.Protocol = strings.ToLower(*req.Protocol)
	}
	if req.URL != nil {
		o.URL = strings.TrimSpace(*req.URL)
	}
	if req.StreamKey != nil {
		o.StreamKeyEnc = s.Box.SealString(strings.TrimSpace(*req.StreamKey), engine.StreamKeyAAD(o.ID))
		o.KeyID = s.Box.KeyID()
	}
	if req.SRTMode != nil {
		o.SRTMode = *req.SRTMode
	}
	if req.SRTPassphrase != nil {
		o.SRTPassphraseEnc = s.Box.SealString(*req.SRTPassphrase, engine.SRTPassphraseAAD(o.ID))
		o.KeyID = s.Box.KeyID()
	}
	if req.Access != nil {
		o.Access = *req.Access
	}
	if req.Enabled != nil {
		o.Enabled = *req.Enabled
	}
	if req.ReconnectMaxS != nil {
		o.ReconnectMaxS = *req.ReconnectMaxS
	}
	if req.UIPosition != nil {
		o.UIPosition = req.UIPosition
	}
	if o.RouteID == "" {
		return errors.New("route_id is required")
	}
	if _, err := s.Store.GetRoute(ctx, o.RouteID); err != nil {
		return errors.New("route_id does not exist")
	}
	if o.Name == "" || len(o.Name) > 100 {
		return errors.New("name is required (max 100 characters)")
	}
	if o.ReconnectMaxS < 1 || o.ReconnectMaxS > 3600 {
		return errors.New("reconnect_max_s must be 1–3600")
	}
	if o.Access != "public" && o.Access != "token" {
		return errors.New("access must be public or token")
	}
	if !validJSON(o.UIPosition) {
		return errors.New("ui_position must be JSON")
	}
	switch o.SRTMode {
	case "", "caller":
	default:
		return errors.New("only SRT caller mode is supported for push outputs")
	}
	switch o.Mode {
	case "push":
		scheme, ok := pushSchemes[o.Protocol]
		if !ok {
			return errors.New("push protocol must be rtmp, rtmps, srt, rtsp or rtsps")
		}
		u, err := url.Parse(o.URL)
		if err != nil || u.Host == "" || u.Scheme != scheme {
			return errors.New("url must be a " + scheme + ":// URL")
		}
		if u.User != nil {
			return errors.New("put credentials in stream_key, not in the URL")
		}
	case "pull":
		switch o.Protocol {
		case "rtmp", "rtsp", "srt", "hls", "llhls", "whep":
		case "rtmps":
			o.Protocol = "rtmp" // one pull output serves both RTMP and RTMPS
		case "rtsps":
			o.Protocol = "rtsp"
		default:
			return errors.New("pull protocol must be rtmp, rtsp, srt, hls, llhls or whep")
		}
		o.URL, o.StreamKeyEnc, o.SRTPassphraseEnc = "", nil, nil
	default:
		return errors.New("mode must be push or pull")
	}
	return nil
}

func (s *Server) listOutputs(w http.ResponseWriter, r *http.Request) {
	os, err := s.Store.ListOutputs(r.Context(), r.URL.Query().Get("route_id"))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]outputView, 0, len(os))
	for _, o := range os {
		out = append(out, s.outputView(o))
	}
	writeJSON(w, http.StatusOK, List[outputView]{Data: out})
}

func (s *Server) getOutput(w http.ResponseWriter, r *http.Request) {
	o, err := s.Store.GetOutput(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "output")
		return
	}
	writeJSON(w, http.StatusOK, s.outputView(o))
}

func (s *Server) createOutput(w http.ResponseWriter, r *http.Request) {
	var req outputRequest
	if !s.decode(w, r, &req) {
		return
	}
	o := &store.Output{ID: ids.New(), Enabled: true, Access: "token", ReconnectMaxS: 30}
	if err := s.applyOutput(r.Context(), o, req, true); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveOutput(r.Context(), o, true); err != nil {
		s.storeErr(w, r, err, "output")
		return
	}
	s.audit(r, "output.create", "output", o.ID, map[string]any{"name": o.Name, "mode": o.Mode, "protocol": o.Protocol, "url": o.URL})
	s.reconcile(r.Context())
	writeJSON(w, http.StatusCreated, s.outputView(o))
}

func (s *Server) updateOutput(w http.ResponseWriter, r *http.Request) {
	var req outputRequest
	if !s.decode(w, r, &req) {
		return
	}
	o, err := s.Store.GetOutput(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "output")
		return
	}
	if err := s.applyOutput(r.Context(), o, req, false); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveOutput(r.Context(), o, false); err != nil {
		s.storeErr(w, r, err, "output")
		return
	}
	s.audit(r, "output.update", "output", o.ID, nil)
	s.reconcile(r.Context())
	writeJSON(w, http.StatusOK, s.outputView(o))
}

func (s *Server) deleteOutput(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteOutput(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "output")
		return
	}
	s.audit(r, "output.delete", "output", id, nil)
	s.reconcile(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// outputToken issues a signed playback token for a pull output.
func (s *Server) outputToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TTLSeconds int `json:"ttl_s"`
	}
	if r.ContentLength != 0 && !s.decode(w, r, &req) {
		return
	}
	if req.TTLSeconds == 0 {
		req.TTLSeconds = 3600
	}
	if req.TTLSeconds < 60 || req.TTLSeconds > 30*86400 {
		s.fail(w, r, http.StatusUnprocessableEntity, "ttl_s must be 60–2592000")
		return
	}
	o, err := s.Store.GetOutput(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "output")
		return
	}
	if o.Mode != "pull" {
		s.fail(w, r, http.StatusConflict, "only pull outputs have playback tokens")
		return
	}
	if s.Engine == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "media engine not running")
		return
	}
	tok, exp := s.Engine.PlaybackToken(o.ID, time.Duration(req.TTLSeconds)*time.Second)
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "expires_at": exp.UnixMilli(),
		"playback": s.Engine.PlaybackURLs(o, tok)})
}
