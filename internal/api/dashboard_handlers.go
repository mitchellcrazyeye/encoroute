package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"signalmedia.live/encoroute/internal/alerts"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/store"
)

// ── preview & telemetry history ─────────────────────────────────────────────

// inputPreview returns signed passthrough preview URLs (WHEP, with LL-HLS as the fallback).
func (s *Server) inputPreview(w http.ResponseWriter, r *http.Request) {
	if s.Engine == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "media engine not running")
		return
	}
	p, err := s.Engine.Preview(chi.URLParam(r, "id"), 2*time.Hour)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "input not found")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) inputHistory(w http.ResponseWriter, r *http.Request) {
	if s.Engine == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "media engine not running")
		return
	}
	in := s.Engine.Input(chi.URLParam(r, "id"))
	if in == nil {
		s.fail(w, r, http.StatusNotFound, "input not found")
		return
	}
	sec, _ := strconv.Atoi(r.URL.Query().Get("seconds"))
	if sec <= 0 || sec > 3600 {
		sec = 300
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": in.History(sec)})
}

// ── alert channels ──────────────────────────────────────────────────────────

type channelView struct {
	*store.AlertChannel
	HasSecret bool `json:"has_secret"`
}

type channelRequest struct {
	Name    *string         `json:"name"`
	Kind    *string         `json:"kind"`
	Config  json.RawMessage `json:"config"`
	Secret  *string         `json:"secret"`
	Enabled *bool           `json:"enabled"`
}

// validateChannel checks a channel's non-secret config for its kind.
func validateChannel(kind string, raw json.RawMessage, hasSecret bool) (json.RawMessage, error) {
	var cfg map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, errors.New("config must be an object")
		}
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	str := func(k string) string { v, _ := cfg[k].(string); return strings.TrimSpace(v) }
	httpsURL := func(host string) error {
		u, err := url.Parse(str("url"))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return errors.New("config.url must be an http(s) URL")
		}
		if host != "" && !strings.HasSuffix(u.Hostname(), host) {
			return errors.New("config.url must be a " + host + " webhook URL")
		}
		return nil
	}
	out := map[string]any{}
	switch kind {
	case "webhook":
		if err := httpsURL(""); err != nil {
			return nil, err
		}
		out["url"] = str("url")
	case "discord":
		if err := httpsURL(""); err != nil {
			return nil, err
		}
		out["url"] = str("url")
	case "slack":
		if err := httpsURL(""); err != nil {
			return nil, err
		}
		out["url"] = str("url")
	case "telegram":
		if str("chat_id") == "" {
			return nil, errors.New("config.chat_id is required")
		}
		if !hasSecret {
			return nil, errors.New("secret (the bot token) is required")
		}
		out["chat_id"] = str("chat_id")
	case "email":
		if str("host") == "" || str("from") == "" {
			return nil, errors.New("config.host and config.from are required")
		}
		to := []string{}
		if l, ok := cfg["to"].([]any); ok {
			for _, x := range l {
				if s, ok := x.(string); ok && strings.Contains(s, "@") {
					to = append(to, strings.TrimSpace(s))
				}
			}
		}
		if len(to) == 0 {
			return nil, errors.New("config.to needs at least one address")
		}
		port := 587.0
		if p, ok := cfg["port"].(float64); ok {
			port = p
		}
		if port < 1 || port > 65535 {
			return nil, errors.New("config.port must be 1–65535")
		}
		out["host"], out["port"], out["from"], out["to"], out["username"] = str("host"), int(port), str("from"), to, str("username")
	default:
		return nil, errors.New("kind must be one of " + strings.Join(alerts.Kinds, ", "))
	}
	b, _ := json.Marshal(out)
	return b, nil
}

func (s *Server) listChannels(w http.ResponseWriter, r *http.Request) {
	cs, err := s.Store.ListAlertChannels(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]channelView, 0, len(cs))
	for _, c := range cs {
		out = append(out, channelView{c, len(c.SecretEnc) > 0})
	}
	writeJSON(w, http.StatusOK, List[channelView]{Data: out})
}

func (s *Server) saveChannel(w http.ResponseWriter, r *http.Request) {
	var req channelRequest
	if !s.decode(w, r, &req) {
		return
	}
	id := chi.URLParam(r, "id")
	insert := id == ""
	c := &store.AlertChannel{ID: ids.New(), Enabled: true, KeyID: s.Box.KeyID()}
	if !insert {
		cur, err := s.Store.GetAlertChannel(r.Context(), id)
		if err != nil {
			s.storeErr(w, r, err, "alert channel")
			return
		}
		c = cur
	}
	if req.Name != nil {
		c.Name = strings.TrimSpace(*req.Name)
	}
	if req.Kind != nil {
		if !insert && *req.Kind != c.Kind {
			s.fail(w, r, http.StatusUnprocessableEntity, "kind cannot be changed")
			return
		}
		c.Kind = *req.Kind
	}
	if req.Enabled != nil {
		c.Enabled = *req.Enabled
	}
	if req.Secret != nil {
		if *req.Secret == "" {
			c.SecretEnc = nil
		} else {
			c.SecretEnc = s.Box.SealString(*req.Secret, alerts.SecretAAD(c.ID))
			c.KeyID = s.Box.KeyID()
		}
	}
	if c.Name == "" || len(c.Name) > 100 {
		s.fail(w, r, http.StatusUnprocessableEntity, "name is required (max 100 characters)")
		return
	}
	cfg := req.Config
	if cfg == nil {
		cfg = c.Config
	}
	norm, err := validateChannel(c.Kind, cfg, len(c.SecretEnc) > 0)
	if err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	c.Config = norm
	if err := s.Store.SaveAlertChannel(r.Context(), c, insert); err != nil {
		s.storeErr(w, r, err, "alert channel")
		return
	}
	s.audit(r, map[bool]string{true: "alert_channel.create", false: "alert_channel.update"}[insert], "alert_channel", c.ID, map[string]string{"name": c.Name, "kind": c.Kind})
	writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[insert], channelView{c, len(c.SecretEnc) > 0})
}

func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteAlertChannel(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "alert channel")
		return
	}
	s.audit(r, "alert_channel.delete", "alert_channel", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

// testChannel sends a sample event to a channel right away and reports the result.
func (s *Server) testChannel(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetAlertChannel(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "alert channel")
		return
	}
	if s.Alerts == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "alert engine not running")
		return
	}
	payload, _ := json.Marshal(map[string]any{"message": "This is a test alert from Encoroute.", "channel": c.Name})
	e := &store.Event{ID: ids.New(), Type: "alert.test", Severity: "info", Payload: payload, CreatedAt: store.NowMS()}
	code, err := s.Alerts.Send(r.Context(), c, e)
	res := map[string]any{"ok": err == nil, "response_code": code}
	if err != nil {
		res["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, res)
}

// ── alert rules ─────────────────────────────────────────────────────────────

type ruleRequest struct {
	Name       *string         `json:"name"`
	EventTypes []string        `json:"event_types"`
	Filter     json.RawMessage `json:"filter"`
	Params     json.RawMessage `json:"params"`
	CooldownS  *int            `json:"cooldown_s"`
	Enabled    *bool           `json:"enabled"`
	ChannelIDs []string        `json:"channel_ids"`
}

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) {
	rs, err := s.Store.ListAlertRules(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, List[*store.AlertRule]{Data: rs})
}

func (s *Server) saveRule(w http.ResponseWriter, r *http.Request) {
	var req ruleRequest
	if !s.decode(w, r, &req) {
		return
	}
	id := chi.URLParam(r, "id")
	insert := id == ""
	a := &store.AlertRule{ID: ids.New(), CooldownS: 300, Enabled: true, ChannelIDs: []string{}}
	if !insert {
		cur, err := s.Store.GetAlertRule(r.Context(), id)
		if err != nil {
			s.storeErr(w, r, err, "alert rule")
			return
		}
		a = cur
	}
	if req.Name != nil {
		a.Name = strings.TrimSpace(*req.Name)
	}
	if req.EventTypes != nil {
		a.EventTypes = req.EventTypes
	}
	if req.Filter != nil {
		var f alerts.Filter
		dec := json.NewDecoder(strings.NewReader(string(req.Filter)))
		dec.DisallowUnknownFields()
		if string(req.Filter) != "null" {
			if err := dec.Decode(&f); err != nil {
				s.fail(w, r, http.StatusUnprocessableEntity, "filter: "+err.Error())
				return
			}
			if f.MinSeverity != "" && !slices.Contains([]string{"info", "warning", "critical"}, f.MinSeverity) {
				s.fail(w, r, http.StatusUnprocessableEntity, "filter.min_severity must be info, warning or critical")
				return
			}
		}
		a.Filter = req.Filter
	}
	if req.Params != nil {
		a.Params = req.Params
	}
	if req.CooldownS != nil {
		a.CooldownS = *req.CooldownS
	}
	if req.Enabled != nil {
		a.Enabled = *req.Enabled
	}
	if req.ChannelIDs != nil {
		a.ChannelIDs = req.ChannelIDs
	}
	switch {
	case a.Name == "" || len(a.Name) > 100:
		s.fail(w, r, http.StatusUnprocessableEntity, "name is required (max 100 characters)")
		return
	case len(a.EventTypes) == 0:
		s.fail(w, r, http.StatusUnprocessableEntity, "event_types needs at least one event type")
		return
	case a.CooldownS < 0 || a.CooldownS > 86400:
		s.fail(w, r, http.StatusUnprocessableEntity, "cooldown_s must be 0–86400")
		return
	}
	for _, t := range a.EventTypes {
		ok := t == "*"
		for _, k := range alerts.EventTypes {
			ok = ok || alerts.TypeMatches(t, k)
		}
		if !ok {
			s.fail(w, r, http.StatusUnprocessableEntity, "unknown event type "+strconv.Quote(t))
			return
		}
	}
	if err := s.Store.SaveAlertRule(r.Context(), a, insert); err != nil {
		if errors.Is(err, store.ErrNotFound) && !insert {
			s.storeErr(w, r, err, "alert rule or channel")
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, r, http.StatusUnprocessableEntity, "unknown channel in channel_ids")
			return
		}
		s.storeErr(w, r, err, "alert rule")
		return
	}
	s.audit(r, map[bool]string{true: "alert_rule.create", false: "alert_rule.update"}[insert], "alert_rule", a.ID, map[string]string{"name": a.Name})
	writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[insert], a)
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteAlertRule(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "alert rule")
		return
	}
	s.audit(r, "alert_rule.delete", "alert_rule", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) alertEventTypes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"event_types": alerts.EventTypes, "channel_kinds": alerts.Kinds})
}

func (s *Server) listDeliveries(w http.ResponseWriter, r *http.Request) {
	ds, err := s.Store.ListDeliveries(r.Context(), r.URL.Query().Get("status"), page(r))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	next := ""
	if p := page(r); len(ds) > 0 && len(ds) == max(p.Limit, 50) {
		next = ds[len(ds)-1].ID
	}
	writeJSON(w, http.StatusOK, List[*store.Delivery]{Data: ds, NextCursor: next})
}

func (s *Server) resendDelivery(w http.ResponseWriter, r *http.Request) {
	d, err := s.Store.GetDelivery(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "delivery")
		return
	}
	d.Status, d.Attempts, d.NextAttemptAt, d.Error = "pending", 0, store.NowMS(), ""
	if err := s.Store.UpdateDelivery(r.Context(), d); err != nil {
		s.internal(w, r, err)
		return
	}
	if s.Alerts != nil {
		s.Alerts.Kick()
	}
	writeJSON(w, http.StatusAccepted, d)
}

// ── embeddable players ──────────────────────────────────────────────────────

type embedRequest struct {
	OutputID       *string         `json:"output_id"`
	Name           *string         `json:"name"`
	Branding       json.RawMessage `json:"branding"`
	AllowedOrigins []string        `json:"allowed_origins"`
	RequireToken   *bool           `json:"require_token"`
	Autoplay       *bool           `json:"autoplay"`
	Muted          *bool           `json:"muted"`
}

// Branding is what an embed can customise.
type Branding struct {
	Title    string `json:"title,omitempty"`
	Accent   string `json:"accent,omitempty"`
	LogoURL  string `json:"logo_url,omitempty"`
	Poster   string `json:"poster_url,omitempty"`
	LogoPos  string `json:"logo_position,omitempty"`
	ShowLive *bool  `json:"show_live_badge,omitempty"`
}

func (s *Server) embedURL(e *store.EmbedPlayer, token string) string {
	u := s.Engine.HTTPBase() + "/embed/" + e.ID
	if token != "" {
		u += "?token=" + url.QueryEscape(token)
	}
	return u
}

type embedView struct {
	*store.EmbedPlayer
	URL         string `json:"url"`
	IframeHTML  string `json:"iframe_html"`
	OutputState string `json:"output_protocol,omitempty"`
}

func (s *Server) viewEmbed(e *store.EmbedPlayer) embedView {
	u := s.embedURL(e, "")
	if e.RequireToken {
		u += "?token=<token>"
	}
	return embedView{EmbedPlayer: e, URL: u,
		IframeHTML: `<iframe src="` + u + `" width="960" height="540" style="border:0;aspect-ratio:16/9;width:100%;height:auto" allow="autoplay; fullscreen; picture-in-picture" allowfullscreen></iframe>`}
}

func (s *Server) listEmbeds(w http.ResponseWriter, r *http.Request) {
	es, err := s.Store.ListEmbeds(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]embedView, 0, len(es))
	for _, e := range es {
		out = append(out, s.viewEmbed(e))
	}
	writeJSON(w, http.StatusOK, List[embedView]{Data: out})
}

func (s *Server) saveEmbed(w http.ResponseWriter, r *http.Request) {
	var req embedRequest
	if !s.decode(w, r, &req) {
		return
	}
	id := chi.URLParam(r, "id")
	insert := id == ""
	e := &store.EmbedPlayer{ID: ids.New(), Tech: "auto", RequireToken: false, Autoplay: true, Muted: true, AllowedOrigins: []string{}}
	if !insert {
		cur, err := s.Store.GetEmbed(r.Context(), id)
		if err != nil {
			s.storeErr(w, r, err, "embed player")
			return
		}
		e = cur
	}
	if req.OutputID != nil {
		if !insert && *req.OutputID != e.OutputID {
			s.fail(w, r, http.StatusUnprocessableEntity, "output_id cannot be changed")
			return
		}
		o, err := s.Store.GetOutput(r.Context(), *req.OutputID)
		if err != nil {
			s.fail(w, r, http.StatusUnprocessableEntity, "output not found")
			return
		}
		if o.Mode != "pull" || !slices.Contains([]string{"whep", "llhls", "hls"}, o.Protocol) {
			s.fail(w, r, http.StatusUnprocessableEntity, "embeds need a pull output over WHEP, LL-HLS or HLS")
			return
		}
		e.OutputID, e.Tech = o.ID, o.Protocol
	}
	if req.Name != nil {
		e.Name = strings.TrimSpace(*req.Name)
	}
	if req.Branding != nil {
		var b Branding
		dec := json.NewDecoder(strings.NewReader(string(req.Branding)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&b); err != nil {
			s.fail(w, r, http.StatusUnprocessableEntity, "branding: "+err.Error())
			return
		}
		for _, u := range []string{b.LogoURL, b.Poster} {
			if u != "" && !strings.HasPrefix(u, "https://") {
				s.fail(w, r, http.StatusUnprocessableEntity, "branding image URLs must start with https://")
				return
			}
		}
		if b.Accent != "" && (len(b.Accent) != 7 || b.Accent[0] != '#') {
			s.fail(w, r, http.StatusUnprocessableEntity, "branding.accent must be a #rrggbb colour")
			return
		}
		e.Branding, _ = json.Marshal(b)
	}
	if req.AllowedOrigins != nil {
		e.AllowedOrigins = []string{}
		for _, o := range req.AllowedOrigins {
			u, err := url.Parse(strings.TrimSpace(o))
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
				s.fail(w, r, http.StatusUnprocessableEntity, "allowed_origins entries must look like https://example.com")
				return
			}
			e.AllowedOrigins = append(e.AllowedOrigins, u.Scheme+"://"+u.Host)
		}
	}
	if req.RequireToken != nil {
		e.RequireToken = *req.RequireToken
	}
	if req.Autoplay != nil {
		e.Autoplay = *req.Autoplay
	}
	if req.Muted != nil {
		e.Muted = *req.Muted
	}
	if e.OutputID == "" {
		s.fail(w, r, http.StatusUnprocessableEntity, "output_id is required")
		return
	}
	if e.Name == "" || len(e.Name) > 100 {
		s.fail(w, r, http.StatusUnprocessableEntity, "name is required (max 100 characters)")
		return
	}
	if err := s.Store.SaveEmbed(r.Context(), e, insert); err != nil {
		s.storeErr(w, r, err, "embed player")
		return
	}
	s.audit(r, map[bool]string{true: "embed.create", false: "embed.update"}[insert], "embed_player", e.ID, map[string]string{"name": e.Name})
	writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[insert], s.viewEmbed(e))
}

func (s *Server) deleteEmbed(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteEmbed(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "embed player")
		return
	}
	s.audit(r, "embed.delete", "embed_player", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

// embedLink signs a link for a token-protected embed.
func (s *Server) embedLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TTLSeconds int `json:"ttl_s"`
	}
	if r.ContentLength != 0 && !s.decode(w, r, &req) {
		return
	}
	if req.TTLSeconds == 0 {
		req.TTLSeconds = 86400
	}
	if req.TTLSeconds < 60 || req.TTLSeconds > 365*86400 {
		s.fail(w, r, http.StatusUnprocessableEntity, "ttl_s must be 60–31536000")
		return
	}
	e, err := s.Store.GetEmbed(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "embed player")
		return
	}
	tok, exp := s.Engine.PlaybackToken("embed:"+e.ID, time.Duration(req.TTLSeconds)*time.Second)
	u := s.embedURL(e, tok)
	writeJSON(w, http.StatusOK, map[string]any{"url": u, "expires_at": exp.UnixMilli(),
		"iframe_html": `<iframe src="` + u + `" width="960" height="540" style="border:0;aspect-ratio:16/9;width:100%;height:auto" allow="autoplay; fullscreen; picture-in-picture" allowfullscreen></iframe>`})
}

// publicEmbed is the player's own config call (no login): branding and playback URLs.
func (s *Server) publicEmbed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	e, err := s.Store.GetEmbed(r.Context(), chi.URLParam(r, "id"))
	if err != nil || s.Engine == nil {
		s.fail(w, r, http.StatusNotFound, "player not found")
		return
	}
	if e.RequireToken && !s.Engine.CheckToken("embed:"+e.ID, r.URL.Query().Get("token")) {
		s.fail(w, r, http.StatusUnauthorized, "this player needs a valid link")
		return
	}
	o, err := s.Store.GetOutput(r.Context(), e.OutputID)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "player not found")
		return
	}
	tok := ""
	if o.Access == "token" {
		tok, _ = s.Engine.PlaybackToken(o.ID, 6*time.Hour)
	}
	src := ""
	if urls := s.Engine.PlaybackURLs(o, tok); len(urls) > 0 {
		src = urls[0].URL
	}
	var b Branding
	_ = json.Unmarshal(e.Branding, &b)
	writeJSON(w, http.StatusOK, map[string]any{"name": e.Name, "tech": o.Protocol, "src": src, "branding": b,
		"autoplay": e.Autoplay, "muted": e.Muted})
}

// embedPage serves the player shell with frame-ancestors set from the embed's allowed origins.
func (s *Server) embedPage(w http.ResponseWriter, r *http.Request) {
	e, err := s.Store.GetEmbed(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	anc := "*"
	if len(e.AllowedOrigins) > 0 {
		anc = "'self' " + strings.Join(e.AllowedOrigins, " ")
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "frame-ancestors "+anc)
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	http.ServeFileFS(w, r, s.Web, "embed.html")
}
