// Package rtsp serves RTSP/RTSPS ingest (ANNOUNCE/RECORD) and playback and implements RTSP
// push (record) and pull. The server is TCP-interleaved only, so it needs one port.
package rtsp

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

// Server runs the RTSP and RTSPS listeners.
type Server struct {
	Engine  *engine.Engine
	Log     *slog.Logger
	Addr    string // ":8554"
	TLSAddr string // ":8322"
	TLS     *tls.Config
}

// Run listens until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	var srvs []*gortsplib.Server
	start := func(addr, proto string, tc *tls.Config) error {
		h := &handler{s: s, proto: proto, ctx: ctx, plays: map[*gortsplib.ServerConn]*playState{}}
		srv := &gortsplib.Server{Handler: h, RTSPAddress: addr, TLSConfig: tc,
			ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, WriteQueueSize: 2048}
		h.srv = srv
		if err := srv.Start(); err != nil {
			return fmt.Errorf("%s listen: %w", proto, err)
		}
		srvs = append(srvs, srv)
		return nil
	}
	if s.Addr != "" {
		if err := start(s.Addr, "rtsp", nil); err != nil {
			return err
		}
	}
	if s.TLSAddr != "" && s.TLS != nil {
		if err := start(s.TLSAddr, "rtsps", s.TLS); err != nil {
			return err
		}
	}
	s.Log.Info("rtsp listening", "rtsp", s.Addr, "rtsps", s.TLSAddr)
	<-ctx.Done()
	for _, srv := range srvs {
		srv.Close()
	}
	return nil
}

type handler struct {
	s     *Server
	proto string
	ctx   context.Context
	srv   *gortsplib.Server

	mu    sync.Mutex
	plays map[*gortsplib.ServerConn]*playState // DESCRIBE → SETUP on the same connection
}

type playState struct {
	pb     *engine.Playback
	stream *gortsplib.ServerStream
	cancel context.CancelFunc
	once   sync.Once
}

func (p *playState) close() {
	p.once.Do(func() {
		p.cancel()
		p.stream.Close()
		p.pb.Close()
	})
}

type recordState struct {
	pub *engine.Publication
}

func split(path string) (kind, id string) {
	p := strings.Trim(path, "/")
	kind, id, _ = strings.Cut(p, "/")
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	return kind, id
}

func token(query string) string {
	q, _ := url.ParseQuery(query)
	return q.Get("token")
}

func status(code base.StatusCode) *base.Response { return &base.Response{StatusCode: code} }

func errStatus(err error) base.StatusCode {
	switch err {
	case engine.ErrUnauthorized:
		return base.StatusUnauthorized
	case engine.ErrNotFound, engine.ErrOffline, engine.ErrDisabled:
		return base.StatusNotFound
	}
	return base.StatusBadRequest
}

func (h *handler) OnConnClose(ctx *gortsplib.ServerHandlerOnConnCloseCtx) {
	h.mu.Lock()
	p := h.plays[ctx.Conn]
	delete(h.plays, ctx.Conn)
	h.mu.Unlock()
	if p != nil {
		p.close()
	}
}

func (h *handler) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	switch st := ctx.Session.UserData().(type) {
	case *recordState:
		st.pub.Close()
	case *playState:
		st.close()
	}
}

// play prepares a per-viewer stream (DESCRIBE, or SETUP without DESCRIBE).
func (h *handler) play(conn *gortsplib.ServerConn, path, query string) (*playState, base.StatusCode) {
	h.mu.Lock()
	if p := h.plays[conn]; p != nil {
		h.mu.Unlock()
		return p, base.StatusOK
	}
	h.mu.Unlock()
	kind, id := split(path)
	if kind != "play" {
		return nil, base.StatusNotFound
	}
	pb, err := h.s.Engine.Play(h.ctx, h.proto, id, token(query))
	if err != nil {
		h.s.Log.Debug("rtsp play refused", "output", id, "err", err)
		return nil, errStatus(err)
	}
	rts, err := mux.NewRTPTracks(pb.Tracks, pb.Plan.Sel, 0)
	if err != nil {
		pb.Close()
		return nil, base.StatusUnsupportedTransport
	}
	desc := &description.Session{}
	byCore := map[int]*mux.RTPTrack{}
	for _, rt := range rts {
		desc.Medias = append(desc.Medias, rt.Media)
		byCore[rt.Core] = rt
	}
	stream := &gortsplib.ServerStream{Server: h.srv, Desc: desc}
	if err := stream.Initialize(); err != nil {
		pb.Close()
		return nil, base.StatusInternalServerError
	}
	rd := pb.Stream.AddReader(core.ReaderOptions{Name: "rtsp:" + id, StartMode: core.StartFromGOP})
	if rd == nil {
		stream.Close()
		pb.Close()
		return nil, base.StatusNotFound
	}
	ctx, cancel := context.WithCancel(h.ctx)
	p := &playState{pb: pb, stream: stream, cancel: cancel}
	go func() {
		defer rd.Close()
		_ = mux.Pump(ctx, rd, func(u *core.Unit) error {
			rt := byCore[u.Track]
			if rt == nil {
				return nil
			}
			pkts, err := rt.Packetize(u)
			if err != nil {
				return nil
			}
			for _, pkt := range pkts {
				_ = stream.WritePacketRTPWithNTP(rt.Media, pkt, u.NTP)
			}
			return nil
		})
	}()
	h.mu.Lock()
	h.plays[conn] = p
	h.mu.Unlock()
	return p, base.StatusOK
}

func (h *handler) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	p, code := h.play(ctx.Conn, ctx.Path, ctx.Query)
	if p == nil {
		return status(code), nil, nil
	}
	return status(base.StatusOK), p.stream, nil
}

func (h *handler) OnAnnounce(ctx *gortsplib.ServerHandlerOnAnnounceCtx) (*base.Response, error) {
	kind, key := split(ctx.Path)
	if kind != "live" {
		return status(base.StatusNotFound), nil
	}
	pub, err := h.s.Engine.Publish(h.ctx, h.proto, key, ctx.Conn.NetConn().RemoteAddr().String())
	if err != nil {
		h.s.Engine.RejectPublish(h.proto, ctx.Conn.NetConn().RemoteAddr().String(), err)
		return status(errStatus(err)), nil
	}
	ctx.Session.SetUserData(&recordState{pub: pub})
	sess := ctx.Session
	go func() {
		select {
		case <-pub.Done():
			sess.Close()
		case <-h.ctx.Done():
		}
	}()
	return status(base.StatusOK), nil
}

func (h *handler) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	switch st := ctx.Session.UserData().(type) {
	case *recordState:
		return status(base.StatusOK), nil, nil
	case *playState: // second and later SETUPs (one per track) must return the same stream
		return status(base.StatusOK), st.stream, nil
	}
	p, code := h.play(ctx.Conn, ctx.Path, ctx.Query)
	if p == nil {
		return status(code), nil, nil
	}
	// The session now owns the viewer; the connection map entry is no longer needed.
	h.mu.Lock()
	delete(h.plays, ctx.Conn)
	h.mu.Unlock()
	ctx.Session.SetUserData(p)
	return status(base.StatusOK), p.stream, nil
}

func (h *handler) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	return status(base.StatusOK), nil
}

func (h *handler) OnRecord(ctx *gortsplib.ServerHandlerOnRecordCtx) (*base.Response, error) {
	st, ok := ctx.Session.UserData().(*recordState)
	if !ok {
		return status(base.StatusBadRequest), nil
	}
	in, err := mux.NewRTPIn(ctx.Session.AnnouncedDescription())
	if err != nil {
		return status(base.StatusUnsupportedTransport), nil
	}
	src, err := st.pub.Attach(in.Tracks)
	if err != nil {
		return status(base.StatusUnauthorized), nil
	}
	sess := ctx.Session
	sess.OnPacketRTPAny(func(medi *description.Media, _ format.Format, pkt *rtp.Packet) {
		pts, ok := sess.PacketPTS(medi, pkt)
		if !ok {
			return
		}
		in.Handle(src, in.Index(medi), pkt, pts)
	})
	return status(base.StatusOK), nil
}

func clientTLS(u *url.URL) *tls.Config {
	return &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
}

// Pull reads a stream from an RTSP/RTSPS server.
func Pull(ctx context.Context, u *url.URL, _ *store.Input, attach engine.AttachFunc) error {
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, TLSConfig: clientTLS(u),
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	if err := c.Start(); err != nil {
		return err
	}
	defer c.Close()
	bu, err := base.ParseURL(u.String())
	if err != nil {
		return err
	}
	desc, _, err := c.Describe(bu)
	if err != nil {
		return err
	}
	in, err := mux.NewRTPIn(desc)
	if err != nil {
		return err
	}
	for _, m := range in.Media {
		if _, err := c.Setup(desc.BaseURL, m, 0, 0); err != nil {
			return err
		}
	}
	src, err := attach(in.Tracks)
	if err != nil {
		return err
	}
	c.OnPacketRTPAny(func(medi *description.Media, _ format.Format, pkt *rtp.Packet) {
		pts, ok := c.PacketPTS(medi, pkt)
		if !ok {
			return
		}
		in.Handle(src, in.Index(medi), pkt, pts)
	})
	if _, err := c.Play(nil); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

// Push publishes a stream to an RTSP/RTSPS server (ANNOUNCE/RECORD).
func Push(ctx context.Context, t engine.PushTarget, r *core.Reader, tracks []*core.Track, sel []int, connected func()) error {
	rts, err := mux.NewRTPTracks(tracks, sel, 0)
	if err != nil {
		return err
	}
	desc := &description.Session{}
	byCore := map[int]*mux.RTPTrack{}
	for _, rt := range rts {
		desc.Medias = append(desc.Medias, rt.Media)
		byCore[rt.Core] = rt
	}
	c := &gortsplib.Client{TLSConfig: clientTLS(t.URL), ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	if err := c.StartRecording(t.URL.String(), desc); err != nil {
		return err
	}
	defer c.Close()
	connected()
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case err := <-done:
			done <- err
			cancel()
		case <-ctx.Done():
		}
	}()
	err = mux.Pump(ctx, r, func(u *core.Unit) error {
		rt := byCore[u.Track]
		if rt == nil {
			return nil
		}
		pkts, err := rt.Packetize(u)
		if err != nil {
			return nil
		}
		for _, pkt := range pkts {
			if err := c.WritePacketRTPWithNTP(rt.Media, pkt, u.NTP); err != nil {
				return err
			}
		}
		return nil
	})
	select {
	case e := <-done:
		if e != nil {
			return e
		}
	default:
	}
	return err
}
