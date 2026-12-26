package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	apispec "signalmedia.live/encoroute/api"
	"signalmedia.live/encoroute/internal/alerts"
	"signalmedia.live/encoroute/internal/api"
	"signalmedia.live/encoroute/internal/auth"
	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/secrets"
	"signalmedia.live/encoroute/internal/store"
	"signalmedia.live/encoroute/internal/tlsmgr"
	"signalmedia.live/encoroute/internal/ws"
	"signalmedia.live/encoroute/web"
)

const setupToken = "test-setup-token-0123456789abcdef"

type env struct {
	t   *testing.T
	url string
	bus *events.Bus
	st  *store.Store
	dir string // the data directory
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(ctx, filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	box, _ := secrets.New(bytes.Repeat([]byte{9}, 32))
	bus := events.NewBus(st, log)
	hub := ws.NewHub(log)
	evs, unsub := bus.Subscribe(64)
	t.Cleanup(unsub)
	go func() {
		for e := range evs {
			hub.Publish("events", "event", e)
		}
	}()
	tm := tlsmgr.New("", "localhost", log)
	tctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	tm.Start(tctx)
	al := alerts.New(st, box, log, "")
	go al.Run(tctx, bus)

	h := api.New(api.Deps{
		Log: log, Store: st, Auth: auth.NewService(st, auth.NewIssuer(box.Derive("jwt", 32), time.Minute), time.Hour, log),
		Tickets: auth.NewTickets(), Box: box, Bus: bus, Hub: hub, TLS: tm, Setup: api.NewSetupGate(setupToken),
		Web: web.Dist(), Spec: apispec.Spec, Version: "test", StartedAt: time.Now(), CookieSecure: false,
		RefreshTTL: time.Hour, TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		StorageRoot: filepath.Join(dir, "storage"), Alerts: al,
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &env{t: t, url: srv.URL, bus: bus, st: st, dir: dir}
}

// client is an HTTP client with its own cookie jar (a "browser") and optional bearer token.
type client struct {
	e     *env
	http  *http.Client
	token string
}

func (e *env) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, http: &http.Client{Jar: jar}}
}

func (c *client) do(method, path string, body any) (int, map[string]any) {
	c.e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.e.url+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(raw) > 0 && strings.Contains(resp.Header.Get("Content-Type"), "json") {
		if err := json.Unmarshal(raw, &out); err != nil {
			c.e.t.Fatalf("%s %s: bad JSON %q", method, path, raw)
		}
	}
	return resp.StatusCode, out
}

func (c *client) must(want int, method, path string, body any) map[string]any {
	c.e.t.Helper()
	got, out := c.do(method, path, body)
	if got != want {
		c.e.t.Fatalf("%s %s: status %d, want %d: %v", method, path, got, want, out)
	}
	return out
}

func (c *client) login(email, pw string) {
	c.e.t.Helper()
	out := c.must(200, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": pw})
	c.token = out["access_token"].(string)
}

const ownerEmail, ownerPW = "owner@example.com", "owner-password-1"

func (e *env) owner() *client {
	c := e.client()
	out := c.must(201, "POST", "/api/v1/setup", map[string]string{"setup_token": setupToken, "email": ownerEmail, "password": ownerPW})
	c.token = out["access_token"].(string)
	return c
}

func TestSetupAndLogin(t *testing.T) {
	e := newEnv(t)
	anon := e.client()
	if out := anon.must(200, "GET", "/api/v1/setup", nil); out["needs_setup"] != true {
		t.Fatal("expected needs_setup")
	}
	anon.must(403, "POST", "/api/v1/setup", map[string]string{"setup_token": "wrong", "email": ownerEmail, "password": ownerPW})
	owner := e.owner()
	anon.must(409, "POST", "/api/v1/setup", map[string]string{"setup_token": setupToken, "email": "x@y.z", "password": ownerPW})

	me := owner.must(200, "GET", "/api/v1/auth/me", nil)
	if me["kind"] != "user" || me["name"] != ownerEmail {
		t.Fatalf("me: %v", me)
	}
	anon.must(401, "GET", "/api/v1/auth/me", nil)
	anon.must(401, "POST", "/api/v1/auth/login", map[string]string{"email": ownerEmail, "password": "wrong-password"})
	anon.must(401, "POST", "/api/v1/auth/login", map[string]string{"email": "nobody@example.com", "password": "whatever-pw"})
	anon.login(strings.ToUpper(ownerEmail), ownerPW) // emails are case-insensitive

	bad := e.client()
	bad.token = "garbage"
	bad.must(401, "GET", "/api/v1/health", nil) // a bad credential is rejected even on public endpoints
	anon.must(400, "POST", "/api/v1/auth/login", map[string]any{"email": ownerEmail, "password": ownerPW, "extra": 1})
}

func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t)
	e.owner()
	c := e.client()
	for i := 0; i < 10; i++ {
		c.must(401, "POST", "/api/v1/auth/login", map[string]string{"email": ownerEmail, "password": "wrong-password"})
	}
	c.must(429, "POST", "/api/v1/auth/login", map[string]string{"email": ownerEmail, "password": ownerPW})
}

func TestRefreshRotationAndReuse(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	first := owner.token
	// Capture the current refresh cookie so we can replay it later, as an attacker would.
	u, _ := http.NewRequest("GET", e.url+"/api/v1/auth/refresh", nil)
	stolen := owner.http.Jar.Cookies(u.URL)
	if len(stolen) != 1 || stolen[0].Name != "enc_refresh" {
		t.Fatalf("refresh cookie not set: %v", stolen)
	}

	out := owner.must(200, "POST", "/api/v1/auth/refresh", nil)
	owner.token = out["access_token"].(string)
	if owner.token == first {
		t.Fatal("refresh returned the same access token")
	}
	owner.must(200, "GET", "/api/v1/auth/me", nil)

	attacker := e.client()
	attacker.http.Jar.SetCookies(u.URL, stolen)
	attacker.must(401, "POST", "/api/v1/auth/refresh", nil)

	// Reuse revokes the whole session, including the legitimate client's new tokens.
	owner.must(401, "GET", "/api/v1/auth/me", nil)
	owner.token = ""
	owner.must(401, "POST", "/api/v1/auth/refresh", nil)
}

func TestLogoutKillsAccessToken(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	owner.must(204, "POST", "/api/v1/auth/logout", nil)
	owner.must(401, "GET", "/api/v1/auth/me", nil)
}

func TestCrossOriginRefreshRefused(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	req, _ := http.NewRequest("POST", e.url+"/api/v1/auth/refresh", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := owner.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-origin refresh: %d", resp.StatusCode)
	}
}

func TestUsersAndRoles(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	created := owner.must(201, "POST", "/api/v1/users", map[string]string{"email": "op@example.com", "password": "operator-pw-1", "role": "operator"})
	opID := created["id"].(string)
	if _, leaked := created["password_hash"]; leaked {
		t.Fatal("password hash returned")
	}
	owner.must(409, "POST", "/api/v1/users", map[string]string{"email": "OP@example.com", "password": "operator-pw-1", "role": "viewer"})
	owner.must(422, "POST", "/api/v1/users", map[string]string{"email": "v@example.com", "password": "short", "role": "viewer"})

	op := e.client()
	op.login("op@example.com", "operator-pw-1")
	op.must(403, "GET", "/api/v1/users", nil)
	op.must(403, "POST", "/api/v1/api-keys", map[string]any{"name": "x", "scopes": []string{"inputs:read"}})
	op.must(200, "GET", "/api/v1/storage-targets", nil)
	op.must(403, "POST", "/api/v1/storage-targets", map[string]any{"name": "x", "kind": "local"})

	// Last owner protections.
	ownerID := owner.must(200, "GET", "/api/v1/auth/me", nil)["id"].(string)
	owner.must(422, "PATCH", "/api/v1/users/"+ownerID, map[string]any{"disabled": true})
	owner.must(409, "PATCH", "/api/v1/users/"+ownerID, map[string]any{"role": "admin"})
	owner.must(422, "DELETE", "/api/v1/users/"+ownerID, nil)

	// Disabling a user takes effect on their very next request.
	owner.must(200, "PATCH", "/api/v1/users/"+opID, map[string]any{"disabled": true})
	op.must(401, "GET", "/api/v1/storage-targets", nil)
	owner.must(204, "DELETE", "/api/v1/users/"+opID, nil)
	owner.must(404, "GET", "/api/v1/users/"+opID, nil)

	// Admins cannot create owners.
	owner.must(201, "POST", "/api/v1/users", map[string]string{"email": "admin@example.com", "password": "admin-pw-123", "role": "admin"})
	admin := e.client()
	admin.login("admin@example.com", "admin-pw-123")
	admin.must(403, "POST", "/api/v1/users", map[string]string{"email": "o2@example.com", "password": "owner-pw-123", "role": "owner"})
	admin.must(201, "POST", "/api/v1/users", map[string]string{"email": "v@example.com", "password": "viewer-pw-123", "role": "viewer"})
}

func TestAPIKeys(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	owner.must(422, "POST", "/api/v1/api-keys", map[string]any{"name": "x", "scopes": []string{"nope:read"}})
	owner.must(422, "POST", "/api/v1/api-keys", map[string]any{"name": "x", "scopes": []string{}})
	out := owner.must(201, "POST", "/api/v1/api-keys", map[string]any{
		"name": "CI", "scopes": []string{"storage:read", "keys:admin"}, "allowed_cidrs": []string{"127.0.0.1"},
	})
	key := out["key"].(string)
	meta := out["api_key"].(map[string]any)
	if !strings.HasPrefix(key, "enc_live_"+meta["prefix"].(string)+"_") {
		t.Fatalf("key %q does not match prefix %v", key, meta["prefix"])
	}
	if meta["allowed_cidrs"].([]any)[0] != "127.0.0.1/32" {
		t.Fatalf("cidr not normalised: %v", meta["allowed_cidrs"])
	}

	k := e.client()
	k.token = key
	k.must(200, "GET", "/api/v1/storage-targets", nil)
	k.must(403, "GET", "/api/v1/users", nil)
	k.must(403, "POST", "/api/v1/auth/password", map[string]string{"current_password": "a", "new_password": "b"})
	me := k.must(200, "GET", "/api/v1/auth/me", nil)
	if me["kind"] != "api_key" {
		t.Fatalf("me: %v", me)
	}
	// A key can only mint keys with scopes it holds.
	k.must(403, "POST", "/api/v1/api-keys", map[string]any{"name": "escalate", "scopes": []string{"users:admin"}})
	k.must(201, "POST", "/api/v1/api-keys", map[string]any{"name": "child", "scopes": []string{"storage:read"}})

	list := owner.must(200, "GET", "/api/v1/api-keys", nil)["data"].([]any)
	if len(list) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(list))
	}
	for _, it := range list {
		if _, leaked := it.(map[string]any)["key_hash"]; leaked {
			t.Fatal("key hash returned")
		}
	}

	owner.must(204, "DELETE", "/api/v1/api-keys/"+meta["id"].(string), nil)
	k.must(401, "GET", "/api/v1/storage-targets", nil)
	owner.must(404, "DELETE", "/api/v1/api-keys/"+meta["id"].(string), nil)

	// IP allow-list.
	out = owner.must(201, "POST", "/api/v1/api-keys", map[string]any{"name": "remote", "scopes": []string{"storage:read"}, "allowed_cidrs": []string{"203.0.113.0/24"}})
	r := e.client()
	r.token = out["key"].(string)
	r.must(401, "GET", "/api/v1/storage-targets", nil)

	// Tampered key with a valid prefix.
	tampered := key[:len(key)-1] + "Z"
	if tampered == key {
		tampered = key[:len(key)-1] + "Y"
	}
	r.token = tampered
	r.must(401, "GET", "/api/v1/storage-targets", nil)
}

func TestStorageTargets(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	local := owner.must(201, "POST", "/api/v1/storage-targets", map[string]any{"name": "Disk", "kind": "local", "path_prefix": "clips"})
	res := owner.must(200, "POST", "/api/v1/storage-targets/"+local["id"].(string)+"/test", nil)
	if res["ok"] != true {
		t.Fatalf("local storage test failed: %v", res)
	}
	owner.must(422, "POST", "/api/v1/storage-targets", map[string]any{"name": "Bad", "kind": "local", "path_prefix": "../etc"})
	owner.must(422, "POST", "/api/v1/storage-targets", map[string]any{"name": "Bad", "kind": "s3", "endpoint": "minio:9000", "bucket": "b"})

	s3 := owner.must(201, "POST", "/api/v1/storage-targets", map[string]any{
		"name": "MinIO", "kind": "s3", "endpoint": "http://127.0.0.1:1", "bucket": "encoroute",
		"access_key": "AKIAEXAMPLE1234", "secret_key": "super-secret", "force_path_style": true, "is_default": true,
	})
	if s3["access_key_hint"] != "…1234" || s3["has_secret_key"] != true {
		t.Fatalf("credential hints wrong: %v", s3)
	}
	for _, f := range []string{"access_key", "secret_key", "access_key_enc", "secret_key_enc"} {
		if _, leaked := s3[f]; leaked {
			t.Fatalf("%s returned", f)
		}
	}
	// Credentials are encrypted at rest.
	var enc []byte
	if err := e.st.DB.QueryRow(`SELECT secret_key_enc FROM storage_targets WHERE id = ?`, s3["id"]).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if len(enc) == 0 || bytes.Contains(enc, []byte("super-secret")) {
		t.Fatal("secret key not encrypted at rest")
	}
	// Unreachable endpoint reports a failure rather than an HTTP error.
	res = owner.must(200, "POST", "/api/v1/storage-targets/"+s3["id"].(string)+"/test", nil)
	if res["ok"] != false || res["error"] == "" {
		t.Fatalf("expected failed check: %v", res)
	}
	// Only one default.
	list := owner.must(200, "GET", "/api/v1/storage-targets", nil)["data"].([]any)
	defaults := 0
	for _, it := range list {
		if it.(map[string]any)["is_default"] == true {
			defaults++
		}
	}
	if defaults != 1 {
		t.Fatalf("expected one default, got %d", defaults)
	}
	// PATCH keeps credentials when they are omitted.
	upd := owner.must(200, "PATCH", "/api/v1/storage-targets/"+s3["id"].(string), map[string]any{"name": "MinIO dev"})
	if upd["has_secret_key"] != true || upd["name"] != "MinIO dev" {
		t.Fatalf("patch: %v", upd)
	}
}

func TestAuditEventsAndSystem(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	owner.must(201, "POST", "/api/v1/api-keys", map[string]any{"name": "x", "scopes": []string{"stats:read"}})
	audit := owner.must(200, "GET", "/api/v1/audit-log", nil)["data"].([]any)
	actions := []string{}
	for _, a := range audit {
		actions = append(actions, a.(map[string]any)["action"].(string))
	}
	if strings.Join(actions, ",") != "api_key.create,setup.complete" {
		t.Fatalf("audit actions: %v", actions)
	}
	if _, err := e.bus.Publish(context.Background(), events.Event{Type: "stream.started", EntityType: "input", EntityID: "in1"}); err != nil {
		t.Fatal(err)
	}
	evs := owner.must(200, "GET", "/api/v1/events?type=stream.started", nil)["data"].([]any)
	if len(evs) != 1 {
		t.Fatalf("events: %v", evs)
	}
	info := owner.must(200, "GET", "/api/v1/system/info", nil)
	if info["version"] != "test" {
		t.Fatalf("info: %v", info)
	}
	if tls := owner.must(200, "GET", "/api/v1/system/tls", nil); tls["source"] != "self-signed" {
		t.Fatalf("tls: %v", tls)
	}
	scopes := owner.must(200, "GET", "/api/v1/scopes", nil)
	if len(scopes["scopes"].([]any)) != len(auth.Scopes) {
		t.Fatal("scopes list incomplete")
	}
}

func TestWebSocketEvents(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	tk := owner.must(201, "POST", "/api/v1/auth/ws-ticket", nil)["ticket"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := strings.Replace(e.url, "http://", "ws://", 1) + "/api/v1/ws?ticket=" + tk

	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	read := func() map[string]any {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]any{}
		_ = json.Unmarshal(data, &m)
		return m
	}
	if m := read(); m["type"] != "hello" {
		t.Fatalf("expected hello, got %v", m)
	}
	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"op":"subscribe","topics":["events","bogus"]}`))
	m := read()
	if m["type"] != "subscribed" || len(m["data"].(map[string]any)["denied"].([]any)) != 1 {
		t.Fatalf("subscribe: %v", m)
	}
	if _, err := e.bus.Publish(ctx, events.Event{Type: "stream.failover_triggered", Severity: events.Warning}); err != nil {
		t.Fatal(err)
	}
	m = read()
	if m["type"] != "event" || m["data"].(map[string]any)["type"] != "stream.failover_triggered" {
		t.Fatalf("event: %v", m)
	}

	// Tickets are single-use.
	if _, _, err := websocket.Dial(ctx, wsURL, nil); err == nil {
		t.Fatal("ticket reused")
	}
}

func TestDashboardAndDocs(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/", "/router/inputs/123"} {
		resp, err := http.Get(e.url + p)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !bytes.Contains(body, []byte("Encoroute")) {
			t.Fatalf("GET %s: %d", p, resp.StatusCode)
		}
	}
	resp, _ := http.Get(e.url + "/api/v1/nope")
	resp.Body.Close()
	if resp.StatusCode != 404 || resp.Header.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("api 404: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp, _ = http.Get(e.url + "/api/openapi.yaml")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.HasPrefix(body, []byte("openapi: 3.1.0")) {
		t.Fatal("openapi spec not served")
	}
}
