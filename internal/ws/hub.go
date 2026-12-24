// Package ws is the WebSocket hub that pushes events and live telemetry to the dashboard.
//
// Protocol (JSON text frames):
//
//	client → {"op":"subscribe","topics":["events","system","stream:<id>"]}
//	client → {"op":"unsubscribe","topics":[...]}
//	client → {"op":"ping"}
//	server → {"type":"hello"|"subscribed"|"unsubscribed"|"pong"|"error"|<message type>,"topic":"...","data":{...},"ts":<unix ms>}
package ws

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"signalmedia.live/encoroute/internal/auth"
)

// Envelope is every server → client message.
type Envelope struct {
	Type  string `json:"type"`
	Topic string `json:"topic,omitempty"`
	Data  any    `json:"data,omitempty"`
	TS    int64  `json:"ts"`
}

// Hub tracks connected clients and their topic subscriptions.
type Hub struct {
	log     *slog.Logger
	mu      sync.RWMutex
	clients map[*client]struct{}
}

type client struct {
	conn   *websocket.Conn
	p      *auth.Principal
	send   chan []byte
	mu     sync.RWMutex
	topics map[string]bool
	once   sync.Once
	cancel context.CancelFunc
}

func NewHub(log *slog.Logger) *Hub {
	return &Hub{log: log, clients: map[*client]struct{}{}}
}

// topicScope is the scope a principal needs to subscribe to a topic.
func topicScope(topic string) (string, bool) {
	switch {
	case topic == "events":
		return "events:read", true
	case topic == "system":
		return "system:read", true
	case strings.HasPrefix(topic, "stream:") && len(topic) > len("stream:"):
		return "stats:read", true
	}
	return "", false
}

// Publish marshals once and queues the message for every client subscribed to topic.
func (h *Hub) Publish(topic, typ string, data any) {
	msg, err := json.Marshal(Envelope{Type: typ, Topic: topic, Data: data, TS: time.Now().UnixMilli()})
	if err != nil {
		h.log.Error("ws marshal", "err", err)
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.clients {
		c.mu.RLock()
		sub := c.topics[topic]
		c.mu.RUnlock()
		if sub {
			c.enqueue(msg)
		}
	}
}

// Clients returns the number of connected clients.
func (h *Hub) Clients() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

func (c *client) enqueue(msg []byte) {
	select {
	case c.send <- msg:
	default: // slow consumer: disconnect rather than buffer without bound
		c.once.Do(func() { c.cancel() })
	}
}

// Serve upgrades the request and runs the client until it disconnects.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	conn, err := websocket.Accept(w, r, nil) // same-origin only (Caddy serves UI and API on one host)
	if err != nil {
		return
	}
	conn.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c := &client{conn: conn, p: p, send: make(chan []byte, 256), topics: map[string]bool{}, cancel: cancel}

	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.clients, c)
		h.mu.Unlock()
	}()

	c.reply("hello", "", map[string]any{"principal": p.Name, "kind": p.Kind})
	go func() {
		defer cancel()
		h.readLoop(ctx, c)
	}()
	h.writeLoop(ctx, c)
	conn.Close(websocket.StatusNormalClosure, "")
}

func (c *client) reply(typ, topic string, data any) {
	msg, _ := json.Marshal(Envelope{Type: typ, Topic: topic, Data: data, TS: time.Now().UnixMilli()})
	c.enqueue(msg)
}

type request struct {
	Op     string   `json:"op"`
	Topics []string `json:"topics"`
}

func (h *Hub) readLoop(ctx context.Context, c *client) {
	for {
		typ, data, err := c.conn.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var req request
		if err := json.Unmarshal(data, &req); err != nil {
			c.reply("error", "", map[string]string{"detail": "invalid JSON"})
			continue
		}
		switch req.Op {
		case "ping":
			c.reply("pong", "", nil)
		case "subscribe":
			ok, denied := []string{}, []string{}
			c.mu.Lock()
			for _, t := range req.Topics {
				if scope, valid := topicScope(t); valid && c.p.Has(scope) {
					c.topics[t] = true
					ok = append(ok, t)
				} else {
					denied = append(denied, t)
				}
			}
			c.mu.Unlock()
			c.reply("subscribed", "", map[string]any{"topics": ok, "denied": denied})
		case "unsubscribe":
			c.mu.Lock()
			for _, t := range req.Topics {
				delete(c.topics, t)
			}
			c.mu.Unlock()
			c.reply("unsubscribed", "", map[string]any{"topics": req.Topics})
		default:
			c.reply("error", "", map[string]string{"detail": "unknown op"})
		}
	}
}

func (h *Hub) writeLoop(ctx context.Context, c *client) {
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-c.send:
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.conn.Write(wctx, websocket.MessageText, msg)
			cancel()
			if err != nil {
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.conn.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
