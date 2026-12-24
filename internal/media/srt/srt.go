// Package srt serves SRT (MPEG-TS over SRT) ingest and playback and implements SRT caller
// push and pull. Stream IDs: "publish:<stream-key>" and "read:<output-id>[:<token>]"; the
// access-control syntax "#!::m=publish,r=<key>" / "#!::m=request,r=<id>,t=<token>" also works.
package srt

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	gosrt "github.com/datarhei/gosrt"

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

const tsChunk = 1316 // 7 × 188-byte TS packets per SRT payload

// Server is an SRT listener.
type Server struct {
	Engine *engine.Engine
	Log    *slog.Logger
	Addr   string // ":8890"
}

type streamID struct {
	publish  bool
	resource string
	token    string
}

func parseStreamID(sid string) (streamID, error) {
	if strings.HasPrefix(sid, "#!::") {
		var s streamID
		mode := "request"
		for _, kv := range strings.Split(sid[4:], ",") {
			k, v, _ := strings.Cut(kv, "=")
			switch k {
			case "r":
				s.resource = v
			case "m":
				mode = v
			case "t":
				s.token = v
			}
		}
		s.publish = mode == "publish"
		if s.resource == "" {
			return s, fmt.Errorf("stream id has no resource")
		}
		return s, nil
	}
	mode, rest, ok := strings.Cut(sid, ":")
	if !ok {
		return streamID{}, fmt.Errorf("stream id must be publish:<key> or read:<output-id>")
	}
	switch mode {
	case "publish":
		return streamID{publish: true, resource: rest}, nil
	case "read", "request", "play":
		id, tok, _ := strings.Cut(rest, ":")
		return streamID{resource: id, token: tok}, nil
	}
	return streamID{}, fmt.Errorf("unknown stream id mode %q", mode)
}

// Run listens until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	cfg := gosrt.DefaultConfig()
	ln, err := gosrt.Listen("srt", s.Addr, cfg)
	if err != nil {
		return fmt.Errorf("srt listen: %w", err)
	}
	s.Log.Info("srt listening", "addr", s.Addr)
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		req, err := ln.Accept2()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			s.Log.Warn("srt accept", "err", err)
			continue
		}
		go s.handle(ctx, req)
	}
}

func (s *Server) handle(ctx context.Context, req gosrt.ConnRequest) {
	remote := req.RemoteAddr().String()
	sid, err := parseStreamID(req.StreamId())
	if err != nil {
		req.Reject(gosrt.REJX_BAD_REQUEST)
		return
	}
	if req.IsEncrypted() {
		// Passphrases for SRT ingest arrive with per-input SRT settings (Step 4).
		req.Reject(gosrt.REJX_UNAUTHORIZED)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if sid.publish {
		pub, err := s.Engine.Publish(ctx, "srt", sid.resource, remote)
		if err != nil {
			s.Engine.RejectPublish("srt", remote, err)
			req.Reject(gosrt.REJX_UNAUTHORIZED)
			return
		}
		defer pub.Close()
		conn, err := req.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		go func() {
			select {
			case <-pub.Done():
			case <-ctx.Done():
			}
			conn.Close()
		}()
		err = mux.ReadTS(conn, pub.Attach)
		s.Log.Info("srt publisher ended", "remote", remote, "err", err)
		return
	}

	pb, err := s.Engine.Play(ctx, "srt", sid.resource, sid.token)
	if err != nil {
		if err == engine.ErrNotFound || err == engine.ErrOffline {
			req.Reject(gosrt.REJX_NOTFOUND)
		} else {
			req.Reject(gosrt.REJX_UNAUTHORIZED)
		}
		return
	}
	defer pb.Close()
	conn, err := req.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	go func() { <-ctx.Done(); conn.Close() }()
	rd := pb.Stream.AddReader(core.ReaderOptions{Name: "srt:" + remote, StartMode: core.StartFromGOP})
	if rd == nil {
		return
	}
	defer rd.Close()
	out, err := mux.NewTSOut(conn, pb.Tracks, pb.Plan.Sel, tsChunk)
	if err != nil {
		return
	}
	err = mux.Pump(ctx, rd, out.Write)
	s.Log.Debug("srt reader ended", "remote", remote, "err", err)
}

// callerConfig builds a caller config from an srt:// URL (streamid, passphrase, latency in µs).
func callerConfig(u *url.URL, streamid, passphrase string, latencyMS int) (gosrt.Config, string, error) {
	cfg := gosrt.DefaultConfig()
	q := u.Query()
	if v := q.Get("streamid"); v != "" {
		cfg.StreamId = v
	}
	if streamid != "" {
		cfg.StreamId = streamid
	}
	if v := q.Get("passphrase"); v != "" {
		cfg.Passphrase = v
	}
	if passphrase != "" {
		cfg.Passphrase = passphrase
	}
	if v := q.Get("latency"); v != "" {
		if us, err := strconv.Atoi(v); err == nil {
			cfg.Latency = time.Duration(us) * time.Microsecond
		}
	}
	if latencyMS > 0 {
		cfg.Latency = time.Duration(latencyMS) * time.Millisecond
	}
	if m := q.Get("mode"); m != "" && m != "caller" {
		return cfg, "", fmt.Errorf("only SRT caller mode is supported for this connection (got %s)", m)
	}
	return cfg, u.Host, nil
}

// Push sends a stream to an SRT listener (caller mode).
func Push(ctx context.Context, t engine.PushTarget, r *core.Reader, tracks []*core.Track, sel []int, connected func()) error {
	cfg, addr, err := callerConfig(t.URL, "", t.Passphrase, 0)
	if err != nil {
		return err
	}
	conn, err := gosrt.DialWithContext(ctx, "srt", addr, cfg)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { <-ctx.Done(); conn.Close() }()
	out, err := mux.NewTSOut(conn, tracks, sel, tsChunk)
	if err != nil {
		return err
	}
	connected()
	return mux.Pump(ctx, r, out.Write)
}

// Pull reads a stream from an SRT listener (caller mode).
func Pull(ctx context.Context, u *url.URL, in *store.Input, attach engine.AttachFunc) error {
	if in.SRTMode == "listener" {
		return fmt.Errorf("SRT listener inputs are push inputs: publish to this server with streamid publish:<key>")
	}
	cfg, addr, err := callerConfig(u, "", "", in.SRTLatencyMS)
	if err != nil {
		return err
	}
	conn, err := gosrt.DialWithContext(ctx, "srt", addr, cfg)
	if err != nil {
		return err
	}
	defer conn.Close()
	go func() { <-ctx.Done(); conn.Close() }()
	return mux.ReadTS(conn, attach)
}
