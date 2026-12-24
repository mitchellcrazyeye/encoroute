// Package alerts matches events against alert rules and delivers them to channels (webhook,
// Discord, Slack, Telegram, email) through a persistent outbox with retries.
package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/secrets"
	"signalmedia.live/encoroute/internal/store"
)

// EventTypes are the events rules can match (for the dashboard's picker).
var EventTypes = []string{
	"stream.started", "stream.stopped", "stream.failover_triggered", "stream.restored", "stream.bitrate_drop",
	"input.pull_failed", "destination.connected", "destination.failed", "destination.ended",
	"recording.started", "recording.completed", "recording.failed", "recording.uploaded",
	"recording.clip_ready", "recording.clip_failed", "upload.failed", "timelapse.export_ready",
	"transcoder.overload", "transcoder.failed", "system.started",
}

// Kinds are the supported channel kinds.
var Kinds = []string{"webhook", "discord", "slack", "telegram", "email"}

// SecretAAD binds a channel's sealed secret to its row.
func SecretAAD(id string) string { return "alert_channels.secret:" + id }

const maxAttempts = 10

// Engine runs the matcher and the delivery worker.
type Engine struct {
	st   *store.Store
	box  *secrets.Box
	log  *slog.Logger
	http *http.Client
	kick chan struct{}
	base string // public URL for links in messages

	mu   sync.Mutex
	last map[string]time.Time // cooldown per rule+entity
}

func New(st *store.Store, box *secrets.Box, log *slog.Logger, publicURL string) *Engine {
	return &Engine{st: st, box: box, log: log, kick: make(chan struct{}, 1), last: map[string]time.Time{},
		base: strings.TrimRight(publicURL, "/"), http: &http.Client{Timeout: 15 * time.Second}}
}

// Run consumes events from the bus until ctx ends.
func (a *Engine) Run(ctx context.Context, bus *events.Bus) {
	evs, unsub := bus.Subscribe(1024)
	defer unsub()
	go a.worker(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-evs:
			if !ok {
				return
			}
			a.match(ctx, e)
		}
	}
}

// Filter narrows a rule.
type Filter struct {
	InputIDs    []string `json:"input_ids,omitempty"`
	MinSeverity string   `json:"min_severity,omitempty"`
}

var sevRank = map[string]int{"info": 0, "warning": 1, "critical": 2}

// TypeMatches reports whether an event type matches a rule pattern ("x.y", "x.*" or "*").
func TypeMatches(pattern, typ string) bool {
	if pattern == "*" || pattern == typ {
		return true
	}
	if p, ok := strings.CutSuffix(pattern, ".*"); ok {
		return strings.HasPrefix(typ, p+".")
	}
	return false
}

func (a *Engine) match(ctx context.Context, e *store.Event) {
	rules, err := a.st.ListAlertRules(ctx)
	if err != nil {
		a.log.Warn("alerts: list rules", "err", err)
		return
	}
	inputID := ""
	queued := false
	for _, r := range rules {
		if !r.Enabled || len(r.ChannelIDs) == 0 {
			continue
		}
		ok := false
		for _, p := range r.EventTypes {
			if TypeMatches(p, e.Type) {
				ok = true
				break
			}
		}
		if !ok {
			continue
		}
		var f Filter
		_ = json.Unmarshal(r.Filter, &f)
		if f.MinSeverity != "" && sevRank[e.Severity] < sevRank[f.MinSeverity] {
			continue
		}
		if len(f.InputIDs) > 0 {
			if inputID == "" {
				inputID = a.inputOf(ctx, e)
			}
			found := false
			for _, id := range f.InputIDs {
				found = found || id == inputID
			}
			if !found {
				continue
			}
		}
		key := r.ID + "|" + e.Type + "|" + e.EntityID
		a.mu.Lock()
		if t, seen := a.last[key]; seen && r.CooldownS > 0 && time.Since(t) < time.Duration(r.CooldownS)*time.Second {
			a.mu.Unlock()
			continue
		}
		a.last[key] = time.Now()
		a.mu.Unlock()
		for _, cid := range r.ChannelIDs {
			d := &store.Delivery{ID: ids.New(), EventID: e.ID, RuleID: r.ID, ChannelID: cid, Status: "pending", NextAttemptAt: store.NowMS()}
			if err := a.st.InsertDelivery(ctx, d); err != nil {
				a.log.Warn("alerts: queue delivery", "err", err)
				continue
			}
			queued = true
		}
	}
	if queued {
		a.Kick()
	}
}

// inputOf finds the input an event is about.
func (a *Engine) inputOf(ctx context.Context, e *store.Event) string {
	switch e.EntityType {
	case "input":
		return e.EntityID
	case "output":
		if o, err := a.st.GetOutput(ctx, e.EntityID); err == nil {
			if r, err := a.st.GetRoute(ctx, o.RouteID); err == nil {
				return r.InputID
			}
		}
	}
	var p struct {
		InputID string `json:"input_id"`
	}
	_ = json.Unmarshal(e.Payload, &p)
	return p.InputID
}

// Kick wakes the worker.
func (a *Engine) Kick() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *Engine) worker(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		ds, err := a.st.DueDeliveries(ctx, store.NowMS(), 20)
		if err != nil && ctx.Err() == nil {
			a.log.Warn("alerts: due deliveries", "err", err)
		}
		for _, d := range ds {
			a.attempt(ctx, d)
		}
		if len(ds) == 20 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-a.kick:
		case <-t.C:
		}
	}
}

func (a *Engine) attempt(ctx context.Context, d *store.Delivery) {
	d.Attempts++
	code, err := a.deliver(ctx, d)
	d.ResponseCode = code
	switch {
	case err == nil:
		d.Status, d.Error = "sent", ""
	case d.Attempts >= maxAttempts || errors.Is(err, errPermanent):
		d.Status, d.Error = "dead", err.Error()
	default:
		d.Status, d.Error = "failed", err.Error()
		backoff := min(time.Duration(1<<min(d.Attempts, 12))*5*time.Second, time.Hour)
		d.NextAttemptAt = time.Now().Add(backoff).UnixMilli()
	}
	if err != nil {
		a.log.Warn("alert delivery failed", "channel", d.ChannelName, "event", d.EventType, "attempt", d.Attempts, "err", err)
	}
	if uerr := a.st.UpdateDelivery(ctx, d); uerr != nil {
		a.log.Warn("alerts: update delivery", "err", uerr)
	}
}

var errPermanent = errors.New("permanent")

func (a *Engine) deliver(ctx context.Context, d *store.Delivery) (int, error) {
	ch, err := a.st.GetAlertChannel(ctx, d.ChannelID)
	if err != nil {
		return 0, fmt.Errorf("%w: channel: %v", errPermanent, err)
	}
	if !ch.Enabled {
		return 0, fmt.Errorf("%w: channel disabled", errPermanent)
	}
	e, err := a.st.GetEvent(ctx, d.EventID)
	if err != nil {
		return 0, fmt.Errorf("%w: event: %v", errPermanent, err)
	}
	return a.Send(ctx, ch, e)
}

// Send delivers one event to one channel now.
func (a *Engine) Send(ctx context.Context, ch *store.AlertChannel, e *store.Event) (int, error) {
	var cfg map[string]any
	_ = json.Unmarshal(ch.Config, &cfg)
	str := func(k string) string { s, _ := cfg[k].(string); return s }
	secret := ""
	if len(ch.SecretEnc) > 0 {
		s, err := a.box.OpenString(ch.SecretEnc, SecretAAD(ch.ID))
		if err != nil {
			return 0, fmt.Errorf("%w: cannot decrypt channel secret", errPermanent)
		}
		secret = s
	}
	title, text := a.Describe(ctx, e)
	switch ch.Kind {
	case "webhook":
		body, _ := json.Marshal(map[string]any{"id": e.ID, "type": e.Type, "severity": e.Severity, "entity_type": e.EntityType,
			"entity_id": e.EntityID, "payload": e.Payload, "created_at": e.CreatedAt, "summary": title, "text": text})
		h := map[string]string{"Content-Type": "application/json", "X-Encoroute-Event": e.Type, "X-Encoroute-Delivery": e.ID}
		if secret != "" {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			m := hmac.New(sha256.New, []byte(secret))
			m.Write([]byte(ts + "."))
			m.Write(body)
			h["X-Encoroute-Signature"] = "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
		}
		return a.post(ctx, str("url"), body, h)
	case "discord":
		body, _ := json.Marshal(map[string]any{"username": "Encoroute", "embeds": []map[string]any{{
			"title": title, "description": text, "color": map[string]int{"info": 0x3b82f6, "warning": 0xf59e0b, "critical": 0xef4444}[e.Severity],
			"timestamp": time.UnixMilli(e.CreatedAt).UTC().Format(time.RFC3339), "footer": map[string]string{"text": e.Type}}}})
		return a.post(ctx, str("url"), body, map[string]string{"Content-Type": "application/json"})
	case "slack":
		body, _ := json.Marshal(map[string]any{"text": "*" + title + "*\n" + text})
		return a.post(ctx, str("url"), body, map[string]string{"Content-Type": "application/json"})
	case "telegram":
		if secret == "" {
			return 0, fmt.Errorf("%w: bot token missing", errPermanent)
		}
		body, _ := json.Marshal(map[string]any{"chat_id": cfg["chat_id"], "text": title + "\n" + text, "disable_web_page_preview": true})
		code, err := a.post(ctx, "https://api.telegram.org/bot"+secret+"/sendMessage", body, map[string]string{"Content-Type": "application/json"})
		if err != nil { // never log the token
			err = errors.New(strings.ReplaceAll(err.Error(), secret, "…"))
		}
		return code, err
	case "email":
		return 0, a.mail(cfg, secret, title, text)
	}
	return 0, fmt.Errorf("%w: unknown channel kind %q", errPermanent, ch.Kind)
}

func (a *Engine) post(ctx context.Context, url string, body []byte, h map[string]string) (int, error) {
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return 0, fmt.Errorf("%w: invalid URL", errPermanent)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errPermanent, err)
	}
	req.Header.Set("User-Agent", "Encoroute-Alerts/1")
	for k, v := range h {
		req.Header.Set(k, v)
	}
	res, err := a.http.Do(req)
	if err != nil {
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) {
			err = ue.Unwrap() // drop the URL, which may hold a token
		}
		return 0, err
	}
	defer res.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(res.Body, 300))
	if res.StatusCode >= 300 {
		err := fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(msg)))
		if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != 408 && res.StatusCode != 429 {
			err = fmt.Errorf("%w: %v", errPermanent, err)
		}
		return res.StatusCode, err
	}
	return res.StatusCode, nil
}

func (a *Engine) mail(cfg map[string]any, password, subject, text string) error {
	host, _ := cfg["host"].(string)
	port := 587
	if p, ok := cfg["port"].(float64); ok && p > 0 {
		port = int(p)
	}
	user, _ := cfg["username"].(string)
	from, _ := cfg["from"].(string)
	var to []string
	if l, ok := cfg["to"].([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok && s != "" {
				to = append(to, s)
			}
		}
	}
	if host == "" || from == "" || len(to) == 0 {
		return fmt.Errorf("%w: host, from and to are required", errPermanent)
	}
	for _, s := range append([]string{from, subject}, to...) {
		if strings.ContainsAny(s, "\r\n") {
			return fmt.Errorf("%w: invalid header value", errPermanent)
		}
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var c *smtp.Client
	var err error
	tc := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if port == 465 {
		conn, derr := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", addr, tc)
		if derr != nil {
			return derr
		}
		c, err = smtp.NewClient(conn, host)
	} else {
		conn, derr := net.DialTimeout("tcp", addr, 15*time.Second)
		if derr != nil {
			return derr
		}
		_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
		c, err = smtp.NewClient(conn, host)
		if err == nil {
			if ok, _ := c.Extension("STARTTLS"); ok {
				err = c.StartTLS(tc)
			} else if user != "" {
				err = errors.New("server does not offer STARTTLS; refusing to send the password in clear")
			}
		}
	}
	if err != nil {
		return err
	}
	defer c.Close()
	if user != "" {
		if err := c.Auth(smtp.PlainAuth("", user, password, host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, t := range to {
		if err := c.Rcpt(t); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	msg := "From: Encoroute <" + from + ">\r\nTo: " + strings.Join(to, ", ") + "\r\nSubject: " + subject +
		"\r\nDate: " + time.Now().Format(time.RFC1123Z) + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
		strings.ReplaceAll(text, "\n", "\r\n") + "\r\n"
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// Describe turns an event into a human-readable title and body.
func (a *Engine) Describe(ctx context.Context, e *store.Event) (string, string) {
	var p map[string]any
	_ = json.Unmarshal(e.Payload, &p)
	get := func(k string) string {
		if v, ok := p[k]; ok && v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	name := e.EntityID
	switch e.EntityType {
	case "input":
		if in, err := a.st.GetInput(ctx, e.EntityID); err == nil {
			name = in.Name
		}
	case "output":
		if n := get("name"); n != "" {
			name = n
		}
	}
	var title string
	lines := []string{}
	switch e.Type {
	case "stream.started":
		title = name + " is live"
		lines = append(lines, "Protocol: "+get("protocol"))
	case "stream.stopped":
		title = name + " went offline"
		if d := get("duration_s"); d != "" {
			lines = append(lines, "Was live for "+d+" s")
		}
	case "stream.failover_triggered":
		title = name + ": failover to " + get("to")
		lines = append(lines, "Reason: "+get("reason"))
	case "stream.restored":
		title = name + ": primary restored"
	case "stream.bitrate_drop":
		title = name + ": bitrate dropped to " + get("percent") + " %"
		lines = append(lines, get("bitrate_kbps")+" kbps against a "+get("average_kbps")+" kbps average for "+get("for_s")+" s")
	case "destination.failed":
		title = "Destination " + name + " failed"
		lines = append(lines, get("protocol")+" "+get("host"), "Error: "+get("error"))
	case "destination.connected":
		title = "Destination " + name + " connected"
	case "destination.ended":
		title = "Destination " + name + " ended: signal lost"
		lines = append(lines, get("protocol")+" "+get("host"), "The connection was closed so the broadcast ends; it reconnects when the signal returns.")
	case "transcoder.overload":
		title = "Transcoder overloaded (" + get("speed") + "× real time)"
		lines = append(lines, get("reason"))
	default:
		title = e.Type
		if name != "" {
			title += ": " + name
		}
		for k, v := range p {
			lines = append(lines, fmt.Sprintf("%s: %v", k, v))
		}
	}
	if errMsg := get("error"); errMsg != "" && e.Type != "destination.failed" && !strings.Contains(strings.Join(lines, "\n"), errMsg) {
		lines = append(lines, "Error: "+errMsg)
	}
	lines = append(lines, "Severity: "+e.Severity+" · "+time.UnixMilli(e.CreatedAt).UTC().Format("2006-01-02 15:04:05 UTC"))
	if a.base != "" {
		lines = append(lines, a.base)
	}
	return "[Encoroute] " + title, strings.Join(lines, "\n")
}
