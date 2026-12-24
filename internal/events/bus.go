// Package events is the in-process event bus. Every event is persisted, then fanned out to
// subscribers (the WebSocket hub now; the alert engine in a later step).
package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"

	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/store"
)

// Severity levels.
const (
	Info     = "info"
	Warning  = "warning"
	Critical = "critical"
)

// Event is what publishers send.
type Event struct {
	Type       string
	Severity   string
	EntityType string
	EntityID   string
	Payload    any
}

// Bus persists and fans out events. Slow subscribers miss events rather than blocking publishers.
type Bus struct {
	st      *store.Store
	log     *slog.Logger
	mu      sync.RWMutex
	subs    map[int]chan *store.Event
	next    int
	dropped atomic.Uint64
}

func NewBus(st *store.Store, log *slog.Logger) *Bus {
	return &Bus{st: st, log: log, subs: map[int]chan *store.Event{}}
}

// Publish stores the event and delivers it to subscribers.
func (b *Bus) Publish(ctx context.Context, e Event) (*store.Event, error) {
	payload, err := json.Marshal(e.Payload)
	if err != nil {
		return nil, err
	}
	if e.Payload == nil {
		payload = []byte("{}")
	}
	if e.Severity == "" {
		e.Severity = Info
	}
	rec := &store.Event{
		ID: ids.New(), Type: e.Type, Severity: e.Severity, EntityType: e.EntityType, EntityID: e.EntityID,
		Payload: payload, CreatedAt: store.NowMS(),
	}
	if err := b.st.InsertEvent(ctx, rec); err != nil {
		return nil, err
	}
	b.mu.RLock()
	for _, ch := range b.subs {
		select {
		case ch <- rec:
		default:
			b.dropped.Add(1)
		}
	}
	b.mu.RUnlock()
	return rec, nil
}

// Subscribe returns a channel of events and a function that ends the subscription.
func (b *Bus) Subscribe(buffer int) (<-chan *store.Event, func()) {
	ch := make(chan *store.Event, buffer)
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = ch
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, id)
			b.mu.Unlock()
			close(ch)
		})
	}
}

// Dropped counts deliveries skipped because a subscriber was full.
func (b *Bus) Dropped() uint64 { return b.dropped.Load() }
