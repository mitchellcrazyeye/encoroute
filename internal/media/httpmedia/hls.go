// Package httpmedia serves the HTTP-based media endpoints: HLS/LL-HLS playback, WHIP ingest
// and WHEP playback. It also implements HLS pull.
package httpmedia

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gohlslib/v2"

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

// Handler serves /hls/, /whip/ and /whep/.
type Handler struct {
	Engine *engine.Engine
	Log    *slog.Logger
	RTC    *WebRTC // nil disables WHIP/WHEP

	mu   sync.Mutex
	hlss map[string]*hlsSession
}

// NewHandler creates the handler and starts the idle sweeper.
func NewHandler(ctx context.Context, eng *engine.Engine, rtc *WebRTC, log *slog.Logger) *Handler {
	h := &Handler{Engine: eng, Log: log, RTC: rtc, hlss: map[string]*hlsSession{}}
	go h.sweep(ctx)
	return h
}

func cors(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match")
	w.Header().Set("Access-Control-Expose-Headers", "Location, Link, ETag")
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cors(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case parts[0] == "hls" && len(parts) >= 3 && (parts[2] == "dvr.m3u8" || parts[2] == "dvr" || parts[2] == "archive.m3u8" || parts[2] == "archive"):
		h.Engine.ServeDVR(w, r, parts[1], strings.Join(parts[2:], "/"))
	case parts[0] == "hls" && len(parts) >= 3:
		h.serveHLS(w, r, parts[1])
	case parts[0] == "whip" && h.RTC != nil:
		h.RTC.serveWHIP(w, r, parts[1:])
	case parts[0] == "whep" && h.RTC != nil:
		h.RTC.serveWHEP(w, r, parts[1:])
	default:
		http.NotFound(w, r)
	}
}

func httpErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, engine.ErrUnauthorized):
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	case errors.Is(err, engine.ErrNotFound), errors.Is(err, engine.ErrDisabled):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, engine.ErrOffline):
		http.Error(w, "stream is offline", http.StatusNotFound)
	case errors.Is(err, engine.ErrIncompatible):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, engine.ErrProcessing):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// bearerOrQuery returns a token from "Authorization: Bearer" or ?token=.
func bearerOrQuery(r *http.Request) string {
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer ") {
		return strings.TrimSpace(a[7:])
	}
	return r.URL.Query().Get("token")
}

// ── HLS / LL-HLS playback ───────────────────────────────────────────────────

// hlsSession is one muxer per output, shared by all of its viewers. It holds one unit of
// demand on the input and closes after 30 s without requests.
type hlsSession struct {
	out    *mux.HLSOut
	pb     *engine.Playback
	cancel context.CancelFunc
	last   atomic.Int64
	done   chan struct{}
}

func (h *Handler) serveHLS(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	o := h.Engine.Output(id)
	if o == nil || o.Config().Mode != "pull" || (o.Config().Protocol != "hls" && o.Config().Protocol != "llhls") {
		http.NotFound(w, r)
		return
	}
	if o.Config().Access == "token" && !h.Engine.CheckToken(id, bearerOrQuery(r)) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sess, err := h.hlsSession(r.Context(), o)
	if err != nil {
		httpErr(w, err)
		return
	}
	sess.last.Store(time.Now().UnixNano())
	sess.out.M.Handle(w, r)
}

func (h *Handler) hlsSession(ctx context.Context, o *engine.Output) (*hlsSession, error) {
	id := o.ID
	h.mu.Lock()
	s := h.hlss[id]
	h.mu.Unlock()
	if s != nil {
		select {
		case <-s.done:
		default:
			if s.pb.Output == o {
				return s, nil
			}
			// The output or its route was reconfigured (new feed, profile or audio source): start
			// a fresh session so viewers get the new stream rather than the old one.
			s.cancel()
			<-s.done
		}
	}
	// Token was checked by the caller; Play re-checks it, so pass a fresh one.
	tok, _ := h.Engine.PlaybackToken(id, time.Minute)
	pb, err := h.Engine.Play(ctx, o.Config().Protocol, id, tok)
	if err != nil {
		return nil, err
	}
	out, err := mux.NewHLSOut(pb.Tracks, pb.Plan.Sel, o.Config().Protocol == "llhls")
	if err != nil {
		pb.Close()
		return nil, err
	}
	rd := pb.Stream.AddReader(core.ReaderOptions{Name: "hls:" + id, StartMode: core.StartFromGOP, Buffer: 2048})
	if rd == nil {
		out.Close()
		pb.Close()
		return nil, engine.ErrOffline
	}
	sctx, cancel := context.WithCancel(context.Background())
	s = &hlsSession{out: out, pb: pb, cancel: cancel, done: make(chan struct{})}
	s.last.Store(time.Now().UnixNano())
	h.mu.Lock()
	if cur := h.hlss[id]; cur != nil {
		select {
		case <-cur.done:
		default: // lost a race with another request
			h.mu.Unlock()
			cancel()
			rd.Close()
			out.Close()
			pb.Close()
			return cur, nil
		}
	}
	h.hlss[id] = s
	h.mu.Unlock()
	go func() {
		defer close(s.done)
		defer pb.Close()
		defer out.Close()
		defer rd.Close()
		_ = mux.Pump(sctx, rd, out.Write)
	}()
	return s, nil
}

func (h *Handler) sweep(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.mu.Lock()
			for _, s := range h.hlss {
				s.cancel()
			}
			h.mu.Unlock()
			return
		case <-t.C:
		}
		cut := time.Now().Add(-30 * time.Second).UnixNano()
		h.mu.Lock()
		for id, s := range h.hlss {
			select {
			case <-s.done:
				delete(h.hlss, id)
				continue
			default:
			}
			if s.last.Load() < cut {
				s.cancel()
				delete(h.hlss, id)
			}
		}
		h.mu.Unlock()
	}
}

// ── HLS pull ────────────────────────────────────────────────────────────────

// PullHLS reads an HLS or LL-HLS stream.
func PullHLS(ctx context.Context, u *url.URL, _ *store.Input, attach engine.AttachFunc) error {
	var c *gohlslib.Client
	var src *core.Source
	c = &gohlslib.Client{
		URI: u.String(),
		OnTracks: func(ts []*gohlslib.Track) error {
			tracks, binders := mux.HLSTracks(c, ts)
			if len(tracks) == 0 {
				return errors.New("no supported tracks in HLS stream")
			}
			s, err := attach(tracks)
			if err != nil {
				return err
			}
			src = s
			for _, b := range binders {
				b(s)
			}
			return nil
		},
	}
	if err := c.Start(); err != nil {
		return err
	}
	defer c.Close()
	done := make(chan error, 1)
	go func() { done <- c.Wait2() }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		_ = src
		return err
	}
}
