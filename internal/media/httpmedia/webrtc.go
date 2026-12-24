package httpmedia

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtpsimpleaudio"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/pion/interceptor"
	"github.com/pion/logging"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/engine"
	"signalmedia.live/encoroute/internal/media/mux"
)

// WebRTC runs WHIP ingest and WHEP playback over one UDP port (plus ICE-TCP on the same port).
type WebRTC struct {
	Engine *engine.Engine
	Log    *slog.Logger
	api    *webrtc.API
	ctx    context.Context

	mu       sync.Mutex
	sessions map[string]*rtcSession
}

type rtcSession struct {
	id    string
	kind  string // whip | whep
	pc    *webrtc.PeerConnection
	once  sync.Once
	onEnd func()
}

func (s *rtcSession) close() {
	s.once.Do(func() {
		_ = s.pc.Close()
		if s.onEnd != nil {
			s.onEnd()
		}
	})
}

const h264Fmtp = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id="

// NewWebRTC opens the ICE port. publicIPs are announced as host candidates (the server's
// public addresses when running behind Docker NAT).
func NewWebRTC(ctx context.Context, eng *engine.Engine, log *slog.Logger, addr string, publicIPs []string) (*WebRTC, error) {
	udp, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("webrtc udp listen: %w", err)
	}
	tcp, err := net.Listen("tcp", addr)
	if err != nil {
		udp.Close()
		return nil, fmt.Errorf("webrtc tcp listen: %w", err)
	}
	lf := logging.NewDefaultLoggerFactory()
	lf.DefaultLogLevel = logging.LogLevelWarn
	se := webrtc.SettingEngine{LoggerFactory: lf}
	se.SetICEUDPMux(webrtc.NewICEUDPMux(lf.NewLogger("ice-udp"), udp))
	se.SetICETCPMux(webrtc.NewICETCPMux(lf.NewLogger("ice-tcp"), tcp, 64))
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4})
	if len(publicIPs) > 0 {
		se.SetNAT1To1IPs(publicIPs, webrtc.ICECandidateTypeHost)
	}
	me := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "goog-remb"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}
	for i, pl := range []string{"42e01f", "42001f", "4d001f", "640c1f", "640032"} {
		if err := me.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
				SDPFmtpLine: h264Fmtp + pl, RTCPFeedback: fb},
			PayloadType: webrtc.PayloadType(102 + 2*i),
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2,
			SDPFmtpLine: "minptime=10;useinbandfec=1"},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		return nil, err
	}
	w := &WebRTC{Engine: eng, Log: log, ctx: ctx, sessions: map[string]*rtcSession{},
		api: webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se))}
	go func() {
		<-ctx.Done()
		w.mu.Lock()
		ss := make([]*rtcSession, 0, len(w.sessions))
		for _, s := range w.sessions {
			ss = append(ss, s)
		}
		w.mu.Unlock()
		for _, s := range ss {
			s.close()
		}
		udp.Close()
		tcp.Close()
	}()
	log.Info("webrtc listening", "addr", addr, "public_ips", publicIPs)
	return w, nil
}

func (w *WebRTC) track(s *rtcSession) {
	w.mu.Lock()
	w.sessions[s.id] = s
	w.mu.Unlock()
	prev := s.onEnd
	s.onEnd = func() {
		w.mu.Lock()
		delete(w.sessions, s.id)
		w.mu.Unlock()
		if prev != nil {
			prev()
		}
	}
}

// deleteSession handles DELETE <resource>/<session-id>.
func (w *WebRTC) deleteSession(rw http.ResponseWriter, kind, id string) {
	w.mu.Lock()
	s := w.sessions[id]
	w.mu.Unlock()
	if s == nil || s.kind != kind {
		http.NotFound(rw, nil)
		return
	}
	s.close()
	rw.WriteHeader(http.StatusOK)
}

func readOffer(r *http.Request) (string, error) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/sdp") {
		return "", fmt.Errorf("Content-Type must be application/sdp")
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// answer applies the offer and returns the complete answer (ICE gathering finishes quickly
// because only the mux host candidates are gathered).
func answer(pc *webrtc.PeerConnection, offer string) (string, error) {
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return "", fmt.Errorf("invalid offer: %w", err)
	}
	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		return "", err
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(ans); err != nil {
		return "", err
	}
	select {
	case <-gathered:
	case <-time.After(5 * time.Second):
	}
	return pc.LocalDescription().SDP, nil
}

func writeAnswer(rw http.ResponseWriter, location, sdp string) {
	rw.Header().Set("Content-Type", "application/sdp")
	rw.Header().Set("Location", location)
	rw.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(rw, sdp)
}

// ── WHIP ────────────────────────────────────────────────────────────────────

func (w *WebRTC) serveWHIP(rw http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(rw, r)
		return
	}
	switch {
	case r.Method == http.MethodDelete && len(parts) == 2:
		w.deleteSession(rw, "whip", parts[1])
		return
	case r.Method == http.MethodPatch:
		http.Error(rw, "trickle ICE is not supported; send a complete offer", http.StatusMethodNotAllowed)
		return
	case r.Method != http.MethodPost || len(parts) != 1:
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	slug := parts[0]
	offer, err := readOffer(r)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusUnsupportedMediaType)
		return
	}
	remote := r.RemoteAddr
	pub, err := w.Engine.Publish(r.Context(), "whip", strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), remote)
	if err == nil && pub.Input().Config().Slug != slug {
		pub.Close()
		err = engine.ErrUnauthorized
	}
	if err != nil {
		w.Engine.RejectPublish("whip", remote, err)
		httpErr(rw, err)
		return
	}
	pc, err := w.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		pub.Close()
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	s := &rtcSession{id: ids.New(), kind: "whip", pc: pc, onEnd: pub.Close}
	w.track(s)
	ing := newWHIPIngest(pc, pub, strings.Count(offer, "m=video"), strings.Count(offer, "m=audio"), w.Log)
	pc.OnTrack(ing.onTrack)
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			s.close()
		}
	})
	go func() {
		select {
		case <-pub.Done():
			s.close()
		case <-w.ctx.Done():
		}
	}()
	sdp, err := answer(pc, offer)
	if err != nil {
		s.close()
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	writeAnswer(rw, "/whip/"+slug+"/"+s.id, sdp)
}

// whipIngest collects the publisher's tracks, attaches them once all expected tracks arrived
// (or after a short wait) and depacketizes RTP into the input's source.
type whipIngest struct {
	pc      *webrtc.PeerConnection
	pub     *engine.Publication
	log     *slog.Logger
	want    int
	start   time.Time
	mu      sync.Mutex
	remotes []*webrtc.TrackRemote
	src     atomic.Pointer[core.Source]
	index   map[*webrtc.TrackRemote]int
	timer   *time.Timer
	once    sync.Once
}

func newWHIPIngest(pc *webrtc.PeerConnection, pub *engine.Publication, nv, na int, log *slog.Logger) *whipIngest {
	g := &whipIngest{pc: pc, pub: pub, log: log, want: min(nv, 1) + min(na, 1), start: time.Now(),
		index: map[*webrtc.TrackRemote]int{}}
	g.timer = time.AfterFunc(5*time.Second, g.attach)
	return g
}

func (g *whipIngest) onTrack(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
	mime := strings.ToLower(t.Codec().MimeType)
	if mime != strings.ToLower(webrtc.MimeTypeH264) && mime != strings.ToLower(webrtc.MimeTypeOpus) {
		g.log.Warn("whip: unsupported codec", "mime", mime)
		go func() { // keep reading so interceptors stay healthy
			for {
				if _, _, err := t.ReadRTP(); err != nil {
					return
				}
			}
		}()
		return
	}
	g.mu.Lock()
	g.remotes = append(g.remotes, t)
	ready := len(g.remotes) >= g.want
	g.mu.Unlock()
	go g.read(t)
	if ready {
		g.attach()
	}
}

func (g *whipIngest) attach() {
	g.once.Do(func() {
		g.timer.Stop()
		g.mu.Lock()
		defer g.mu.Unlock()
		var tracks []*core.Track
		// Video first, so track 0 is the program's video.
		for pass := 0; pass < 2; pass++ {
			for _, t := range g.remotes {
				isVideo := t.Kind() == webrtc.RTPCodecTypeVideo
				if (pass == 0) != isVideo {
					continue
				}
				g.index[t] = len(tracks)
				if isVideo {
					tracks = append(tracks, &core.Track{Kind: core.Video, Codec: core.H264, ClockRate: 90000})
				} else {
					tracks = append(tracks, &core.Track{Kind: core.Audio, Codec: core.Opus, ClockRate: 48000,
						SampleRate: 48000, ChannelCount: int(max(t.Codec().Channels, 1))})
				}
			}
		}
		if len(tracks) == 0 {
			g.pub.Close()
			return
		}
		src, err := g.pub.Attach(tracks)
		if err != nil {
			return
		}
		g.src.Store(src)
		for _, t := range g.remotes {
			if t.Kind() == webrtc.RTPCodecTypeVideo {
				g.requestKeyframe(t)
			}
		}
	})
}

func (g *whipIngest) requestKeyframe(t *webrtc.TrackRemote) {
	_ = g.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(t.SSRC())}})
}

func (g *whipIngest) read(t *webrtc.TrackRemote) {
	isVideo := t.Kind() == webrtc.RTPCodecTypeVideo
	clock := int64(t.Codec().ClockRate)
	var h264dec *rtph264.Decoder
	var opusdec *rtpsimpleaudio.Decoder
	if isVideo {
		h264dec, _ = (&format.H264{PayloadTyp: 96, PacketizationMode: 1}).CreateDecoder()
	} else {
		opusdec, _ = (&format.Opus{PayloadTyp: 111, ChannelCount: 2}).CreateDecoder()
	}
	var (
		started bool
		base    time.Duration // arrival offset of the first packet, aligns the tracks
		lastTS  uint32
		ticks   int64
		gotKey  bool
		lastPLI time.Time
	)
	for {
		pkt, _, err := t.ReadRTP()
		if err != nil {
			return
		}
		src := g.src.Load()
		if src == nil {
			continue
		}
		if !started {
			started, base, lastTS = true, time.Since(g.start), pkt.Timestamp
		}
		ticks += int64(int32(pkt.Timestamp - lastTS))
		lastTS = pkt.Timestamp
		pts := base + core.TicksToDuration(ticks, int(clock))
		i := g.idx(t)
		if isVideo {
			au, err := h264dec.Decode(pkt)
			if err != nil {
				continue
			}
			if !gotKey {
				if !h264.IsRandomAccess(au) {
					if time.Since(lastPLI) > time.Second {
						g.requestKeyframe(t)
						lastPLI = time.Now()
					}
					continue
				}
				gotKey = true
			}
			src.WriteVideo(i, pts, pts, au)
		} else {
			frame, err := opusdec.Decode(pkt)
			if err != nil {
				continue
			}
			src.WriteAudio(i, pts, frame)
		}
	}
}

func (g *whipIngest) idx(t *webrtc.TrackRemote) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if i, ok := g.index[t]; ok {
		return i
	}
	return -1
}

// ── WHEP ────────────────────────────────────────────────────────────────────

func (w *WebRTC) serveWHEP(rw http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(rw, r)
		return
	}
	switch {
	case r.Method == http.MethodDelete && len(parts) == 2:
		w.deleteSession(rw, "whep", parts[1])
		return
	case r.Method == http.MethodPatch:
		http.Error(rw, "trickle ICE is not supported; send a complete offer", http.StatusMethodNotAllowed)
		return
	case r.Method != http.MethodPost || len(parts) != 1:
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := parts[0]
	offer, err := readOffer(r)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusUnsupportedMediaType)
		return
	}
	pb, err := w.Engine.Play(r.Context(), "whep", id, bearerOrQuery(r))
	if err != nil {
		httpErr(rw, err)
		return
	}
	rts, err := mux.NewRTPTracks(pb.Tracks, pb.Plan.Sel, 1200)
	if err != nil {
		pb.Close()
		httpErr(rw, err)
		return
	}
	pc, err := w.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		pb.Close()
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithCancel(w.ctx)
	s := &rtcSession{id: ids.New(), kind: "whep", pc: pc, onEnd: func() { cancel(); pb.Close() }}
	w.track(s)

	locals := map[int]*webrtc.TrackLocalStaticRTP{}
	byCore := map[int]*mux.RTPTrack{}
	for _, rt := range rts {
		var cap webrtc.RTPCodecCapability
		switch rt.Codec {
		case core.H264:
			cap = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: h264Fmtp + "42e01f"}
		case core.Opus:
			cap = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}
		default:
			continue
		}
		lt, err := webrtc.NewTrackLocalStaticRTP(cap, string(rt.Codec), "encoroute")
		if err != nil {
			s.close()
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		sender, err := pc.AddTrack(lt)
		if err != nil {
			s.close()
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		go func() { // drain RTCP (PLI/NACK feedback is handled by the interceptors)
			buf := make([]byte, 1500)
			for {
				if _, _, err := sender.Read(buf); err != nil {
					return
				}
			}
		}()
		locals[rt.Core], byCore[rt.Core] = lt, rt
	}
	connected := make(chan struct{})
	var connOnce sync.Once
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		switch st {
		case webrtc.PeerConnectionStateConnected:
			connOnce.Do(func() { close(connected) })
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			s.close()
		}
	})
	sdp, err := answer(pc, offer)
	if err != nil {
		s.close()
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	go func() {
		select {
		case <-connected:
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
			s.close()
			return
		}
		rd := pb.Stream.AddReader(core.ReaderOptions{Name: "whep:" + s.id, StartMode: core.StartAtNextKey})
		if rd == nil {
			s.close()
			return
		}
		defer rd.Close()
		err := mux.Pump(ctx, rd, func(u *core.Unit) error {
			rt, lt := byCore[u.Track], locals[u.Track]
			if rt == nil {
				return nil
			}
			pkts, err := rt.Packetize(u)
			if err != nil {
				return nil
			}
			for _, p := range pkts {
				if err := lt.WriteRTP(p); err != nil && !errors.Is(err, io.ErrClosedPipe) {
					return err
				}
			}
			return nil
		})
		if errors.Is(err, mux.ErrStreamEnded) {
			s.close()
		}
	}()
	writeAnswer(rw, "/whep/"+id+"/"+s.id, sdp)
}

var _ = rtp.Packet{}
