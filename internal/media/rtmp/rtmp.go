// Package rtmp serves RTMP/RTMPS ingest and playback and implements RTMP push and pull.
package rtmp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/bluenviron/gortmplib"

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

const ioTimeout = 10 * time.Second

// Server accepts RTMP (and, with TLS, RTMPS) connections.
type Server struct {
	Engine  *engine.Engine
	Log     *slog.Logger
	Addr    string      // ":1935"
	TLSAddr string      // ":1936"
	TLS     *tls.Config // used for TLSAddr
}

// Run listens until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	var lns []net.Listener
	if s.Addr != "" {
		ln, err := net.Listen("tcp", s.Addr)
		if err != nil {
			return fmt.Errorf("rtmp listen: %w", err)
		}
		lns = append(lns, ln)
		go s.serve(ctx, ln, "rtmp")
	}
	if s.TLSAddr != "" && s.TLS != nil {
		ln, err := tls.Listen("tcp", s.TLSAddr, s.TLS)
		if err != nil {
			return fmt.Errorf("rtmps listen: %w", err)
		}
		lns = append(lns, ln)
		go s.serve(ctx, ln, "rtmps")
	}
	s.Log.Info("rtmp listening", "rtmp", s.Addr, "rtmps", s.TLSAddr)
	<-ctx.Done()
	for _, ln := range lns {
		ln.Close()
	}
	return nil
}

func (s *Server) serve(ctx context.Context, ln net.Listener, proto string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.Log.Warn("rtmp accept", "err", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go func() {
			defer conn.Close()
			if err := s.handle(ctx, conn, proto); err != nil && ctx.Err() == nil {
				s.Log.Info("rtmp session ended", "remote", conn.RemoteAddr().String(), "err", err)
			}
		}()
	}
}

// lastSegment returns the final path element: the stream key for publishers, the output id for players.
func lastSegment(u *url.URL) string {
	p := strings.Trim(u.Path, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	return p
}

func (s *Server) handle(ctx context.Context, conn net.Conn, proto string) error {
	remote := conn.RemoteAddr().String()
	_ = conn.SetDeadline(time.Now().Add(ioTimeout))
	sc := &gortmplib.ServerConn{RW: conn}
	if err := sc.Initialize(); err != nil {
		return err
	}
	if err := sc.AcceptConn(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { <-ctx.Done(); conn.Close() }()

	if sc.Publish {
		pub, err := s.Engine.Publish(ctx, proto, lastSegment(sc.URL), remote)
		if err != nil {
			s.Engine.RejectPublish(proto, remote, err)
			_ = sc.RejectAction()
			return err
		}
		defer pub.Close()
		go func() {
			select {
			case <-pub.Done():
				cancel()
			case <-ctx.Done():
			}
		}()
		if err := sc.AcceptAction(); err != nil {
			return err
		}
		r := &gortmplib.Reader{Conn: sc}
		if err := r.Initialize(); err != nil {
			return err
		}
		if _, err := mux.BindRTMPReader(r, pub.Attach); err != nil {
			return err
		}
		for {
			_ = conn.SetDeadline(time.Now().Add(ioTimeout)) // both: the server also writes acknowledgements
			if err := r.Read(); err != nil {
				return err
			}
		}
	}

	pb, err := s.Engine.Play(ctx, proto, lastSegment(sc.URL), sc.URL.Query().Get("token"))
	if err != nil {
		_ = sc.RejectAction()
		return err
	}
	defer pb.Close()
	if err := sc.AcceptAction(); err != nil {
		return err
	}
	rd := pb.Stream.AddReader(core.ReaderOptions{Name: "rtmp:" + remote, StartMode: core.StartFromGOP})
	if rd == nil {
		return mux.ErrStreamEnded
	}
	defer rd.Close()
	_ = conn.SetDeadline(time.Now().Add(ioTimeout))
	out, err := mux.NewRTMPOut(sc, pb.Tracks, pb.Plan.Sel)
	if err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Time{})
	return mux.Pump(ctx, rd, func(u *core.Unit) error {
		_ = conn.SetWriteDeadline(time.Now().Add(ioTimeout))
		return out.Write(u)
	})
}

// clientURL splits rtmp://host/app/stream?q the way ffmpeg and OBS do: the last path segment
// (with any query) is the stream name sent in publish/play, the rest is the app and tcUrl.
// gortmplib takes the stream name from the URL fragment; left in the path it would become part
// of the app, with an empty stream name, which YouTube, Twitch and nginx-rtmp all refuse.
func clientURL(u *url.URL) *url.URL {
	nu := *u
	if nu.Fragment != "" {
		return &nu
	}
	p := strings.Trim(nu.Path, "/")
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return &nu // only an app: nothing to split
	}
	nu.Path, nu.RawPath = "/"+p[:i], ""
	nu.Fragment = p[i+1:]
	if nu.RawQuery != "" {
		nu.Fragment += "?" + nu.RawQuery
		nu.RawQuery = ""
	}
	return &nu
}

func clientTLS(u *url.URL) *tls.Config {
	return &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
}

// explainPushErr turns a bare connection drop during setup into something actionable. RTMP
// servers (YouTube, Twitch, Facebook) refuse a bad stream key by closing the connection after
// the publish command, without an error message, so the client only sees EOF or a reset.
func explainPushErr(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("destination closed the connection during setup (%v): usually the stream key was rejected; check it is current and copied without extra characters", err)
	}
	return err
}

// Push sends a stream to an RTMP/RTMPS destination.
func Push(ctx context.Context, t engine.PushTarget, r *core.Reader, tracks []*core.Track, sel []int, connected func()) error {
	dctx, cancel := context.WithTimeout(ctx, ioTimeout)
	c := &gortmplib.Client{URL: clientURL(t.URL), Publish: true, TLSConfig: clientTLS(t.URL)}
	err := c.Initialize(dctx)
	cancel()
	if err != nil {
		return explainPushErr(err)
	}
	defer c.Close()
	conn := c.NetConn()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { <-ctx.Done(); conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(ioTimeout))
	out, err := mux.NewRTMPOut(c, tracks, sel)
	if err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Time{})
	connected()
	return mux.Pump(ctx, r, func(u *core.Unit) error {
		_ = conn.SetWriteDeadline(time.Now().Add(ioTimeout))
		return out.Write(u)
	})
}

// Pull reads a stream from an RTMP/RTMPS server.
func Pull(ctx context.Context, u *url.URL, _ *store.Input, attach engine.AttachFunc) error {
	dctx, cancel := context.WithTimeout(ctx, ioTimeout)
	c := &gortmplib.Client{URL: clientURL(u), Publish: false, TLSConfig: clientTLS(u)}
	err := c.Initialize(dctx)
	cancel()
	if err != nil {
		return err
	}
	defer c.Close()
	conn := c.NetConn()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { <-ctx.Done(); conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(ioTimeout))
	r := &gortmplib.Reader{Conn: c}
	if err := r.Initialize(); err != nil {
		return err
	}
	if _, err := mux.BindRTMPReader(r, attach); err != nil {
		return err
	}
	for {
		_ = conn.SetDeadline(time.Now().Add(ioTimeout))
		if err := r.Read(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
}
