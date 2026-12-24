package api_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"signalmedia.live/encoroute/internal/events"
)

func TestAlertsDeliverSignedWebhook(t *testing.T) {
	e := newEnv(t)
	c := e.owner()
	type hit struct {
		sig  string
		body string
	}
	hits := make(chan hit, 4)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hits <- hit{r.Header.Get("X-Encoroute-Signature"), string(b)}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()

	// Validation.
	c.must(422, "POST", "/api/v1/alerts/channels", map[string]any{"name": "x", "kind": "pager", "config": map[string]any{}})
	c.must(422, "POST", "/api/v1/alerts/channels", map[string]any{"name": "x", "kind": "telegram", "config": map[string]any{"chat_id": "1"}})
	ch := c.must(201, "POST", "/api/v1/alerts/channels", map[string]any{
		"name": "Hook", "kind": "webhook", "config": map[string]any{"url": hook.URL, "junk": 1}, "secret": "s3cret"})
	if ch["has_secret"] != true || ch["config"].(map[string]any)["junk"] != nil {
		t.Fatalf("channel view: %v", ch)
	}
	cid := ch["id"].(string)
	c.must(422, "POST", "/api/v1/alerts/rules", map[string]any{"name": "r", "event_types": []string{"nope.event"}, "channel_ids": []string{cid}})
	c.must(422, "POST", "/api/v1/alerts/rules", map[string]any{"name": "r", "event_types": []string{"system.*"}, "channel_ids": []string{"01J00000000000000000000000"}})
	rule := c.must(201, "POST", "/api/v1/alerts/rules", map[string]any{"name": "System", "event_types": []string{"system.*"}, "channel_ids": []string{cid}, "cooldown_s": 0})
	if ids := rule["channel_ids"].([]any); len(ids) != 1 {
		t.Fatalf("rule channels: %v", rule)
	}

	// The test button sends right away.
	res := c.must(200, "POST", "/api/v1/alerts/channels/"+cid+"/test", nil)
	if res["ok"] != true {
		t.Fatalf("test send: %v", res)
	}
	<-hits

	// A matching event is queued, delivered and signed.
	if _, err := e.bus.Publish(context.Background(), events.Event{Type: "system.started", Payload: map[string]string{"version": "t"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case h := <-hits:
		ts, v1, _ := strings.Cut(strings.TrimPrefix(h.sig, "t="), ",v1=")
		m := hmac.New(sha256.New, []byte("s3cret"))
		m.Write([]byte(ts + "." + h.body))
		if hex.EncodeToString(m.Sum(nil)) != v1 || !strings.Contains(h.body, `"type":"system.started"`) {
			t.Fatalf("bad delivery %q %s", h.sig, h.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("webhook not delivered")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		d := c.must(200, "GET", "/api/v1/alerts/deliveries", nil)["data"].([]any)
		if len(d) == 1 && d[0].(map[string]any)["status"] == "sent" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery log: %v", d)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Non-matching events are ignored; deleting the channel removes it from the rule.
	e.bus.Publish(context.Background(), events.Event{Type: "stream.started"})
	c.must(204, "DELETE", "/api/v1/alerts/channels/"+cid, nil)
	rules := c.must(200, "GET", "/api/v1/alerts/rules", nil)["data"].([]any)
	if got := rules[0].(map[string]any)["channel_ids"].([]any); len(got) != 0 {
		t.Fatalf("rule still points at a deleted channel: %v", got)
	}
	select {
	case h := <-hits:
		t.Fatalf("unexpected delivery %s", h.body)
	case <-time.After(300 * time.Millisecond):
	}
}
