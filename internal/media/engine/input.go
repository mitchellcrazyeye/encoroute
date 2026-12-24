package engine

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/auth"
	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/store"
)

// Input is the runtime of one input: its switcher (program bus), current publisher or puller,
// demand count and telemetry.
type Input struct {
	ID string
	e  *Engine
	sw *core.Switcher

	mu         sync.Mutex
	cfg        *store.Input
	applied    *store.Input // config the puller/publisher currently reflects
	pub        *Publication
	demand     int
	idle       *time.Timer
	pullCancel context.CancelFunc
	pullDone   chan struct{}
	closed     bool

	primary   *core.Source // the publisher's or puller's source
	primaryAt time.Time
	fo        failover
	dvr       *dvrRun

	live      bool
	liveSince time.Time
	proto     string
	remote    string
	tracks    []*core.Track
	lastErr   string
	lastErrAt time.Time

	// telemetry
	sampleAt  time.Time
	lastBytes uint64
	lastVideo uint64
	hist      history
	drop      bitrateDrop
	stats     Stats
}

// Stats is an input's live telemetry (also published on the "stream:<id>" WebSocket topic).
type Stats struct {
	Live        bool            `json:"live"`
	Since       int64           `json:"since,omitempty"`
	Protocol    string          `json:"protocol,omitempty"`
	Remote      string          `json:"remote,omitempty"`
	Tracks      []core.Info     `json:"tracks"`
	BitrateKbps float64         `json:"bitrate_kbps"`
	FPS         float64         `json:"fps"`
	GOPms       int64           `json:"gop_ms,omitempty"`
	BFrames     bool            `json:"b_frames"`
	Readers     int             `json:"readers"`
	Demand      int             `json:"demand"`
	Pulling     bool            `json:"pulling"`
	Error       string          `json:"error,omitempty"`
	ErrorAt     int64           `json:"error_at,omitempty"`
	OnAir       string          `json:"on_air,omitempty"` // which source the program carries: primary | backup | slate
	Failover    *FailoverStatus `json:"failover,omitempty"`
	DVR         *DVRStatus      `json:"dvr,omitempty"`
	Playing     *PlayStatus     `json:"playing,omitempty"` // file inputs
}

func newInput(e *Engine, cfg *store.Input) *Input {
	in := &Input{ID: cfg.ID, e: e, cfg: cfg}
	in.sw = core.NewSwitcher(cfg.Slug)
	return in
}

// update stores a new config and reports whether it changed.
func (in *Input) update(cfg *store.Input) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	changed := in.cfg.UpdatedAt != cfg.UpdatedAt
	in.cfg = cfg
	return changed
}

// Config returns the current configuration.
func (in *Input) Config() *store.Input {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.cfg
}

func demandDriven(c *store.Input) bool {
	return c.Mode == "test" || c.Mode == "file" || (c.Mode == "pull" && c.OnDemand)
}

func sourceChanged(a, b *store.Input) bool {
	return a == nil || a.Mode != b.Mode || a.Protocol != b.Protocol || a.SourceURL != b.SourceURL ||
		string(a.SourceSecretEnc) != string(b.SourceSecretEnc) || string(a.TestOptions) != string(b.TestOptions) ||
		string(a.MediaOptions) != string(b.MediaOptions) ||
		a.SRTMode != b.SRTMode || a.SRTLatencyMS != b.SRTLatencyMS || a.Enabled != b.Enabled || a.OnDemand != b.OnDemand
}

// apply brings publisher and puller in line with the current config.
func (in *Input) apply() {
	in.mu.Lock()
	cfg, prev := in.cfg, in.applied
	in.applied = cfg
	var kick *Publication
	if in.pub != nil && (!cfg.Enabled || cfg.Mode != "push" ||
		(prev != nil && string(prev.StreamKeyHash) != string(cfg.StreamKeyHash))) {
		kick = in.pub
	}
	var wait chan struct{}
	if in.pullCancel != nil && (sourceChanged(prev, cfg) || !in.wantPullerLocked()) {
		wait = in.stopPullerLocked()
	}
	in.mu.Unlock()
	if kick != nil {
		kick.Close()
	}
	if wait != nil {
		<-wait
	}
	in.mu.Lock()
	if in.pullCancel == nil && in.wantPullerLocked() {
		in.startPullerLocked()
	}
	foOff := in.fo.armed && !failoverConfigured(cfg)
	if params := in.fo.params; params != nil && cfg.SlateID != "" && (prev == nil || prev.SlateID != cfg.SlateID) {
		in.e.slates.ensure(cfg.SlateID, *params)
	}
	in.mu.Unlock()
	if foOff {
		in.disarm()
	}
	in.applyDVR()
}

func (in *Input) wantPullerLocked() bool {
	c := in.cfg
	if in.closed || !c.Enabled || (c.Mode != "pull" && c.Mode != "test" && c.Mode != "file") {
		return false
	}
	return !demandDriven(c) || in.demand > 0
}

func (in *Input) shutdown() {
	in.disarm()
	in.stopDVR()
	in.mu.Lock()
	in.closed = true
	pub := in.pub
	var wait chan struct{}
	if in.pullCancel != nil {
		wait = in.stopPullerLocked()
	}
	if in.idle != nil {
		in.idle.Stop()
	}
	in.mu.Unlock()
	if pub != nil {
		pub.Close()
	}
	if wait != nil {
		<-wait
	}
	in.sw.Close()
}

// ── demand ──────────────────────────────────────────────────────────────────

func (in *Input) acquire() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.demand++
	if in.idle != nil {
		in.idle.Stop()
		in.idle = nil
	}
	if in.pullCancel == nil && in.wantPullerLocked() {
		in.startPullerLocked()
	}
}

func (in *Input) release() {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.demand > 0 {
		in.demand--
	}
	if in.demand > 0 || !demandDriven(in.cfg) || in.pullCancel == nil {
		return
	}
	after := time.Duration(in.cfg.OnDemandCloseAfterMS) * time.Millisecond
	if in.idle != nil {
		in.idle.Stop()
	}
	in.idle = time.AfterFunc(after, func() {
		in.mu.Lock()
		var wait chan struct{}
		if in.demand == 0 && in.pullCancel != nil {
			wait = in.stopPullerLocked()
		}
		in.idle = nil
		in.mu.Unlock()
		if wait != nil {
			<-wait
		}
	})
}

// ── sources ─────────────────────────────────────────────────────────────────

// attach registers the publisher's or puller's source. It goes on air at once unless a backup or
// slate is on air, in which case the failover watchdog restores it after restore_after_ms.
func (in *Input) attach(proto, remote string, tracks []*core.Track) *core.Source {
	src := in.sw.Add("primary", tracks)
	in.mu.Lock()
	wasLive := in.live
	in.live, in.proto, in.remote, in.tracks = true, proto, remote, tracks
	in.primary, in.primaryAt = src, time.Now()
	if !wasLive {
		in.liveSince = time.Now()
	}
	in.lastErr = ""
	in.armLocked()
	direct := !in.fo.armed || (in.fo.onAir == "primary" && in.fo.manual == "")
	learn := failoverConfigured(in.cfg)
	slug := in.cfg.Slug
	in.mu.Unlock()
	if direct {
		in.sw.Activate(src)
	}
	if learn {
		go in.learnFormat(in.e.ctx, src)
	}
	if !wasLive {
		in.e.event("stream.started", events.Info, "input", in.ID, map[string]any{
			"protocol": proto, "remote": remote, "tracks": core.Describe(tracks)})
	}
	in.e.log.Info("input live", "input", slug, "protocol", proto, "remote", remote, "tracks", core.Describe(tracks))
	return src
}

// detach removes a source; the input goes offline unless a newer source already replaced it.
func (in *Input) detach(src *core.Source) {
	if src == nil {
		return
	}
	src.Detach()
	in.mu.Lock()
	if in.primary != src {
		in.mu.Unlock()
		return
	}
	in.primary = nil
	wasLive, since := in.live, in.liveSince
	in.live = false
	armed := in.fo.armed
	slug := in.cfg.Slug
	in.mu.Unlock()
	if wasLive {
		in.e.event("stream.stopped", events.Warning, "input", in.ID, map[string]any{
			"duration_s": int(time.Since(since).Seconds())})
		in.e.log.Info("input offline", "input", slug)
	}
	if armed {
		in.checkFailover("primary disconnected")
	}
}

func (in *Input) setError(err error) {
	in.mu.Lock()
	in.lastErr, in.lastErrAt = err.Error(), time.Now()
	in.mu.Unlock()
}

// ── publishing ──────────────────────────────────────────────────────────────

// Publication is a pushed source (RTMP, SRT, RTSP RECORD, WHIP).
type Publication struct {
	in       *Input
	Protocol string
	Remote   string
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	src      *core.Source
	once     sync.Once
}

// Input returns the input being published to.
func (p *Publication) Input() *Input { return p.in }

// Attach registers the publisher's tracks; the returned source receives its units.
func (p *Publication) Attach(tracks []*core.Track) (*core.Source, error) {
	if p.ctx.Err() != nil {
		return nil, ErrUnauthorized
	}
	src := p.in.attach(p.Protocol, p.Remote, tracks)
	p.mu.Lock()
	p.src = src
	p.mu.Unlock()
	return src, nil
}

// Done is closed when the publisher is kicked (key rotated, input disabled or deleted, or a
// newer publisher took over).
func (p *Publication) Done() <-chan struct{} { return p.ctx.Done() }

// Close ends the publication.
func (p *Publication) Close() {
	p.once.Do(func() {
		p.cancel()
		p.mu.Lock()
		src := p.src
		p.mu.Unlock()
		in := p.in
		in.mu.Lock()
		if in.pub == p {
			in.pub = nil
		}
		in.mu.Unlock()
		in.detach(src)
	})
}

// StreamKey formats: "sk_<8 base62 prefix>_<32 base62 secret>".
const streamKeyPrefixLen, streamKeySecretLen = 8, 32

// GenerateStreamKey returns a new stream key, its lookup prefix and its SHA-256 hash.
func GenerateStreamKey() (key, prefix string, hash []byte) {
	prefix = auth.RandomBase62(streamKeyPrefixLen)
	key = "sk_" + prefix + "_" + auth.RandomBase62(streamKeySecretLen)
	h := sha256.Sum256([]byte(key))
	return key, prefix, h[:]
}

func parseStreamKey(key string) (prefix string, ok bool) {
	parts := strings.Split(key, "_")
	if len(parts) != 3 || parts[0] != "sk" || len(parts[1]) != streamKeyPrefixLen || len(parts[2]) != streamKeySecretLen {
		return "", false
	}
	return parts[1], true
}

// Publish authorises a publisher by stream key. A newer publisher on the same input takes over
// (an encoder reconnecting after a network drop must not wait for its old session to time out).
func (e *Engine) Publish(ctx context.Context, protocol, key, remote string) (*Publication, error) {
	prefix, ok := parseStreamKey(strings.TrimSpace(key))
	if !ok {
		return nil, ErrUnauthorized
	}
	cfg, err := e.st.GetInputByKeyPrefix(ctx, prefix)
	if err != nil {
		return nil, ErrUnauthorized
	}
	h := sha256.Sum256([]byte(strings.TrimSpace(key)))
	if subtle.ConstantTimeCompare(h[:], cfg.StreamKeyHash) != 1 {
		return nil, ErrUnauthorized
	}
	if !cfg.Enabled {
		return nil, ErrDisabled
	}
	if cfg.Mode != "push" {
		return nil, fmt.Errorf("input %q is not a push input", cfg.Slug)
	}
	in := e.Input(cfg.ID)
	if in == nil {
		return nil, ErrNotFound
	}
	pctx, cancel := context.WithCancel(e.ctx)
	p := &Publication{in: in, Protocol: protocol, Remote: remote, ctx: pctx, cancel: cancel}
	in.mu.Lock()
	if in.closed {
		in.mu.Unlock()
		cancel()
		return nil, ErrNotFound
	}
	old := in.pub
	in.pub = p
	in.mu.Unlock()
	if old != nil {
		e.log.Info("publisher replaced", "input", cfg.Slug, "old", old.Remote, "new", remote)
		old.Close()
	}
	return p, nil
}

// RejectPublish records a refused publish attempt (rate-limited by the caller's protocol).
func (e *Engine) RejectPublish(protocol, remote string, err error) {
	e.log.Warn("publish rejected", "protocol", protocol, "remote", remote, "err", err)
}

// ── pulling ─────────────────────────────────────────────────────────────────

func (in *Input) startPullerLocked() {
	ctx, cancel := context.WithCancel(in.e.ctx)
	done := make(chan struct{})
	in.pullCancel, in.pullDone = cancel, done
	cfg := in.cfg
	go func() {
		defer close(done)
		in.runPuller(ctx, cfg)
	}()
}

func (in *Input) stopPullerLocked() chan struct{} {
	in.pullCancel()
	done := in.pullDone
	in.pullCancel, in.pullDone = nil, nil
	return done
}

// SourceAAD is the AEAD binding for an input's sealed source URL.
func SourceAAD(id string) string { return "inputs.source_url:" + id }

func (in *Input) sourceURL(cfg *store.Input) (*url.URL, error) {
	raw := cfg.SourceURL
	if len(cfg.SourceSecretEnc) > 0 {
		s, err := in.e.box.OpenString(cfg.SourceSecretEnc, SourceAAD(cfg.ID))
		if err != nil {
			return nil, fmt.Errorf("cannot decrypt source URL: %w", err)
		}
		raw = s
	}
	return url.Parse(raw)
}

func (in *Input) runPuller(ctx context.Context, cfg *store.Input) {
	backoff := time.Second
	failing := false
	for ctx.Err() == nil {
		var src *core.Source
		var mu sync.Mutex
		attach := func(tracks []*core.Track) (*core.Source, error) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			s := in.attach(cfg.Protocol, sourceLabel(cfg), tracks)
			mu.Lock()
			src = s
			mu.Unlock()
			return s, nil
		}
		started := time.Now()
		var err error
		switch cfg.Mode {
		case "test":
			err = in.e.tests.run(ctx, cfg, attach)
		case "file":
			err = in.e.playFiles(ctx, in, cfg, attach)
		default:
			err = in.pullOnce(ctx, cfg, attach)
		}
		mu.Lock()
		s := src
		mu.Unlock()
		if ctx.Err() != nil {
			in.disarm() // stopped on purpose (no demand, disabled, changed): no slate
			in.detach(s)
			return
		}
		in.detach(s)
		if err == nil {
			err = errors.New("source ended")
		}
		in.setError(err)
		if !failing {
			in.e.event("input.pull_failed", events.Warning, "input", in.ID, map[string]any{"error": err.Error()})
			failing = true
		}
		in.e.log.Warn("pull failed", "input", cfg.Slug, "err", err, "retry_in", backoff)
		if time.Since(started) > 30*time.Second {
			backoff, failing = time.Second, false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (in *Input) pullOnce(ctx context.Context, cfg *store.Input, attach AttachFunc) error {
	u, err := in.sourceURL(cfg)
	if err != nil {
		return err
	}
	proto := cfg.Protocol
	switch proto {
	case "rtmps":
		proto = "rtmp"
	case "rtsps":
		proto = "rtsp"
	case "llhls":
		proto = "hls"
	}
	f := in.e.pullers[proto]
	if f == nil {
		return fmt.Errorf("pulling %s is not supported", cfg.Protocol)
	}
	return f(ctx, u, cfg, attach)
}

// sourceLabel is a display form of the source without credentials.
func sourceLabel(cfg *store.Input) string {
	switch cfg.Mode {
	case "test":
		return cfg.SourceURL
	case "file":
		return "media library"
	}
	if u, err := url.Parse(cfg.SourceURL); err == nil {
		u.User = nil
		u.RawQuery = ""
		return u.String()
	}
	return cfg.Protocol
}

// ── telemetry ───────────────────────────────────────────────────────────────

func (in *Input) sample() *Stats {
	prog, live := in.sw.Program()
	now := time.Now()
	in.mu.Lock()
	defer in.mu.Unlock()
	st := Stats{Live: live && in.live, Protocol: in.proto, Remote: in.remote, Demand: in.demand,
		Pulling: in.pullCancel != nil, Error: in.lastErr, Tracks: []core.Info{}}
	if !in.lastErrAt.IsZero() && in.lastErr != "" {
		st.ErrorAt = in.lastErrAt.UnixMilli()
	}
	if st.Live {
		st.Since = in.liveSince.UnixMilli()
	}
	if prog != nil {
		tracks := prog.Tracks()
		for i, t := range tracks {
			st.Tracks = append(st.Tracks, t.Info(i))
		}
		st.Readers = prog.ReaderCount()
		counters := prog.Stats.Snapshot()
		var bytes, vunits uint64
		vi := prog.VideoTrack()
		for i, c := range counters {
			bytes += c.Bytes
			if i == vi {
				vunits = c.Units
				st.GOPms = c.GOP.Milliseconds()
				st.BFrames = c.Reordered
			}
		}
		if dt := now.Sub(in.sampleAt).Seconds(); !in.sampleAt.IsZero() && dt > 0 && bytes >= in.lastBytes {
			st.BitrateKbps = float64(bytes-in.lastBytes) * 8 / 1000 / dt
			st.FPS = float64(vunits-in.lastVideo) / dt
		}
		in.lastBytes, in.lastVideo = bytes, vunits
	}
	in.sampleAt = now
	if live {
		if a, _ := in.sw.Active(); a != nil {
			st.OnAir = a.Label
		}
	}
	if !live {
		st.BitrateKbps, st.FPS = 0, 0
	}
	st.Failover = in.failoverStatusLocked()
	st.DVR = in.dvrStatusLocked()
	if in.cfg.Mode == "file" {
		st.Playing = in.e.PlayStatus(in.ID)
	}
	in.stats = st
	in.hist.add(now, st)
	if st.Live && (st.OnAir == "" || st.OnAir == "primary") {
		if ev := in.drop.check(now, st.BitrateKbps); ev != nil {
			go in.e.event("stream.bitrate_drop", events.Warning, "input", in.ID, ev)
		}
	} else {
		in.drop = bitrateDrop{}
	}
	if !st.Live && prog == nil && !st.Pulling {
		return nil // nothing to publish for idle inputs
	}
	return &st
}

// Status returns the last sampled telemetry.
func (in *Input) Status() Stats {
	_, live := in.sw.Program()
	in.mu.Lock()
	defer in.mu.Unlock()
	st := in.stats
	st.Live = live && in.live
	st.Demand = in.demand
	st.Pulling = in.pullCancel != nil
	st.Failover = in.failoverStatusLocked()
	st.DVR = in.dvrStatusLocked()
	st.Playing = nil
	if in.cfg.Mode == "file" {
		st.Playing = in.e.PlayStatus(in.ID)
	}
	st.OnAir = ""
	if live {
		if a, _ := in.sw.Active(); a != nil {
			st.OnAir = a.Label
		}
	}
	if st.Tracks == nil {
		st.Tracks = []core.Info{}
	}
	if !live {
		st.BitrateKbps, st.FPS = 0, 0
	}
	if !st.Live {
		st.Since = 0
	}
	return st
}

// waitReady waits until the program has carried at least one unit and every video track
// has its parameter sets (so muxers can write their headers).
func waitReady(ctx context.Context, prog *core.Stream, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	t := time.NewTicker(25 * time.Millisecond)
	defer t.Stop()
	for {
		ready := true
		units := uint64(0)
		for _, c := range prog.Stats.Snapshot() {
			units += c.Units
		}
		for _, tr := range prog.Tracks() {
			if tr.Kind == core.Video && !tr.HasParams() {
				ready = false
			}
		}
		if ready && units > 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for the stream to start")
		case <-prog.Done():
			return fmt.Errorf("stream ended")
		case <-t.C:
		}
	}
}
