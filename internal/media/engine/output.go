package engine

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"path"
	"reflect"
	"strings"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/store"
)

// Output is the runtime of one output: a push session with reconnects, or a playback endpoint.
type Output struct {
	ID      string
	e       *Engine
	cfg     *store.Output
	route   *store.Route
	profile *store.Profile // nil: passthrough
	amap    *AudioMap      // nil: every audio track
	in      *Input
	inOn    bool

	mu       sync.Mutex
	cancel   context.CancelFunc
	done     chan struct{}
	state    string
	err      string
	since    time.Time
	plan     *Plan
	attempts int
	viewers  int
}

// OutputStatus is an output's runtime state for the API and dashboard.
type OutputStatus struct {
	State    string `json:"state"` // disabled | ready | waiting | connecting | live | retrying | incompatible | error
	Error    string `json:"error,omitempty"`
	Since    int64  `json:"since,omitempty"`
	Attempts int    `json:"attempts,omitempty"`
	Viewers  int    `json:"viewers,omitempty"`
	Plan     *Plan  `json:"plan,omitempty"`
}

func newOutput(e *Engine, cfg *store.Output, r *store.Route, p *store.Profile, in *Input) *Output {
	o := &Output{ID: cfg.ID, e: e, cfg: cfg, route: r, profile: p, in: in, inOn: in.Config().Enabled, state: "idle"}
	o.amap, _ = ParseAudioMap(r.AudioMap) // validated by the API
	return o
}

func (o *Output) same(cfg *store.Output, r *store.Route, p *store.Profile, in *Input) bool {
	pu, ou := int64(0), int64(0)
	if p != nil {
		pu = p.UpdatedAt
	}
	if o.profile != nil {
		ou = o.profile.UpdatedAt
	}
	return sameOutputCfg(o.cfg, cfg) && sameRouteCfg(o.route, r) && o.in == in &&
		o.inOn == in.Config().Enabled && pu == ou
}

// sameOutputCfg and sameRouteCfg ignore the canvas position, so moving a node in the dashboard
// never reconnects a destination.
func sameOutputCfg(a, b *store.Output) bool {
	x, y := *a, *b
	x.UIPosition, y.UIPosition, x.UpdatedAt, y.UpdatedAt = nil, nil, 0, 0
	return reflect.DeepEqual(x, y)
}

func sameRouteCfg(a, b *store.Route) bool {
	x, y := *a, *b
	x.UIPosition, y.UIPosition, x.UpdatedAt, y.UpdatedAt = nil, nil, 0, 0
	return reflect.DeepEqual(x, y)
}

// resolved is what an output reads: a program, the plan for it and the feed it comes from.
type resolved struct {
	prog    *core.Stream
	plan    Plan
	sw      *core.Switcher // the feed's switcher (watch for layout changes)
	release func()
}

// resolve picks the feed for this output: the input itself (passthrough), the route's processor
// (transcode profile or channel-level audio map) and, if the protocol needs it, an audio-only
// conversion on top. Video is only encoded by a profile attached to the route. wait bounds how
// long to wait for media (0: until ctx ends).
func (o *Output) resolve(ctx context.Context, wait time.Duration) (*resolved, error) {
	in := o.in
	var rels []func()
	release := func() {
		for i := len(rels) - 1; i >= 0; i-- {
			rels[i]()
		}
	}
	in.acquire()
	rels = append(rels, in.release)
	waitFeed := func(f feed, d time.Duration) (*core.Stream, error) {
		wctx, cancel := ctx, context.CancelFunc(func() {})
		if d > 0 {
			wctx, cancel = context.WithTimeout(ctx, d)
		}
		defer cancel()
		prog, err := f.Switcher().WaitProgram(wctx, true)
		if err != nil {
			return nil, ErrOffline
		}
		rd := 15 * time.Second
		if d > 0 {
			rd = d
		}
		if err := waitReady(ctx, prog, rd); err != nil {
			return nil, ErrOffline
		}
		return prog, nil
	}
	// A route can take its audio from another input: the mix re-times that input's audio onto
	// this one's video, copying both (no encoding).
	var base feed = in
	mixed := ""
	if aid := o.route.AudioInputID; aid != "" && aid != in.ID {
		if ai := o.e.Input(aid); ai != nil {
			mf := o.e.mixFor(in, ai, o.route.AudioMode)
			mf.acquire()
			rels = append(rels, mf.release)
			base, mixed = mf, ai.Config().Name
			if wait > 0 {
				wait += mixAudioWait
			}
		}
	}
	prog, err := waitFeed(base, wait)
	if err != nil {
		release()
		return nil, err
	}
	var f feed = base
	var order []int
	var procs []string
	tracks := prog.Tracks()
	spec := procSpec{Profile: o.profile, AudioMap: o.amap}
	if o.amap != nil && o.profile == nil {
		if sel, ok := o.amap.selection(tracks); ok {
			order, spec.AudioMap = sel, nil // whole tracks only: no processing
		}
	}
	notes := []string{}
	if mixed != "" {
		if o.route.AudioMode == "add" {
			notes = append(notes, "audio added from "+mixed)
		} else {
			notes = append(notes, "audio from "+mixed)
		}
	}
	if spec.Profile != nil || spec.AudioMap != nil {
		if spec.Profile != nil {
			spec.Reason = fmt.Sprintf("profile %q on route %q", spec.Profile.Name, o.route.Name)
		} else {
			spec.Reason = fmt.Sprintf("audio map on route %q", o.route.Name)
		}
		if c := o.e.Capabilities(); c.Error != "" { // fail fast: the process can't start
			release()
			return nil, fmt.Errorf("%w: %s", ErrProcessing, c.Error)
		}
		p := o.e.processor(base, spec)
		p.use(o.ID, "output "+o.cfg.Name)
		p.acquire()
		rels = append(rels, func() { p.unuse(o.ID); p.release() })
		procs = append(procs, p.Key)
		if prog, err = waitFeed(p, max(wait, 20*time.Second)); err != nil {
			release()
			if st := p.Status(); st.Error != "" {
				return nil, fmt.Errorf("%w: %s", ErrProcessing, st.Error)
			}
			return nil, err
		}
		f, order = p, nil
		tracks = prog.Tracks()
		if spec.encodesVideo() {
			notes = append(notes, "video encoded by profile "+spec.Profile.Name)
		} else if spec.AudioMap != nil {
			notes = append(notes, "audio map applied (video copied)")
		}
		if o.cfg.Rendition != "" && spec.Profile != nil {
			k := -1
			for i, r := range spec.Profile.Renditions {
				if r.Name == o.cfg.Rendition {
					k = i
				}
			}
			if k < 0 {
				release()
				return nil, fmt.Errorf("profile %q has no rendition %q", spec.Profile.Name, o.cfg.Rendition)
			}
			n := 0
			for i, t := range tracks {
				if t.Kind == core.Video {
					if n == k {
						order = append(order, i)
					}
					n++
				}
			}
			order = append(order, audioTracks(tracks)...)
		}
	}
	plan := PlanFor(o.cfg.Protocol, tracks, f.reordered(), order)
	if plan.OK() && plan.AudioConvert != "" {
		conv := procSpec{AudioCodec: plan.AudioConvert, Reason: "audio conversion to " + plan.AudioConvert + " for " + o.cfg.Protocol}
		if c := o.e.Capabilities(); c.Error != "" { // fail fast: the process can't start
			release()
			return nil, fmt.Errorf("%w: %s", ErrProcessing, c.Error)
		}
		p := o.e.processor(f, conv)
		p.use(o.ID, "output "+o.cfg.Name)
		p.acquire()
		rels = append(rels, func() { p.unuse(o.ID); p.release() })
		procs = append(procs, p.Key)
		if prog, err = waitFeed(p, max(wait, 20*time.Second)); err != nil {
			release()
			if st := p.Status(); st.Error != "" {
				return nil, fmt.Errorf("audio conversion: %s", st.Error)
			}
			return nil, err
		}
		// The conversion outputs video tracks first, then audio tracks, in source order.
		if order != nil {
			pos := map[int]int{}
			n := 0
			for i, t := range tracks {
				if t.Kind == core.Video {
					pos[i] = n
					n++
				}
			}
			for _, i := range audioTracks(tracks) {
				pos[i] = n
				n++
			}
			var no []int
			for _, i := range order {
				no = append(no, pos[i])
			}
			order = no
		}
		f = p
		note := "audio converted to " + plan.AudioConvert
		if !spec.encodesVideo() {
			note += " (video copied)" // only true when no profile encoded the video first
		}
		notes = append(notes, note)
		plan = PlanFor(o.cfg.Protocol, prog.Tracks(), f.reordered(), order)
	}
	plan.Notes = append(notes, plan.Notes...)
	plan.Processors = procs
	switch {
	case spec.encodesVideo():
		plan.Mode = "transcode"
	case len(procs) > 0:
		plan.Mode = "audio"
	}
	return &resolved{prog: prog, plan: plan, sw: f.Switcher(), release: release}, nil
}

// Config returns the output's configuration.
func (o *Output) Config() *store.Output { return o.cfg }

// Input returns the input this output is routed from.
func (o *Output) Input() *Input { return o.in }

func (o *Output) enabled() bool { return o.cfg.Enabled && o.route.Enabled && o.inOn }

func (o *Output) setState(state, errMsg string) {
	o.mu.Lock()
	if o.state != state {
		o.since = time.Now()
	}
	o.state, o.err = state, errMsg
	o.mu.Unlock()
}

// Status returns the output's runtime state.
func (o *Output) Status() OutputStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	st := OutputStatus{State: o.state, Error: o.err, Attempts: o.attempts, Viewers: o.viewers, Plan: o.plan}
	if !o.since.IsZero() {
		st.Since = o.since.UnixMilli()
	}
	return st
}

func (o *Output) start() {
	if !o.enabled() {
		o.setState("disabled", "")
		return
	}
	if o.cfg.Mode != "push" {
		o.setState("ready", "")
		return
	}
	if o.e.pushers[pushProto(o.cfg.Protocol)] == nil {
		o.setState("error", fmt.Sprintf("pushing %s is not supported", o.cfg.Protocol))
		return
	}
	ctx, cancel := context.WithCancel(o.e.ctx)
	o.mu.Lock()
	o.cancel, o.done = cancel, make(chan struct{})
	done := o.done
	o.mu.Unlock()
	go func() {
		defer close(done)
		o.run(ctx)
	}()
}

func (o *Output) stop() {
	o.mu.Lock()
	cancel, done := o.cancel, o.done
	o.cancel, o.done = nil, nil
	o.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func pushProto(p string) string {
	switch p {
	case "rtmps":
		return "rtmp"
	case "rtsps":
		return "rtsp"
	}
	return p
}

// StreamKeyAAD and SRTPassphraseAAD bind sealed output secrets to their row.
func StreamKeyAAD(id string) string     { return "outputs.stream_key:" + id }
func SRTPassphraseAAD(id string) string { return "outputs.srt_passphrase:" + id }

func (o *Output) target() (PushTarget, error) {
	u, err := url.Parse(o.cfg.URL)
	if err != nil {
		return PushTarget{}, fmt.Errorf("invalid destination URL: %w", err)
	}
	key, err := o.e.box.OpenString(o.cfg.StreamKeyEnc, StreamKeyAAD(o.ID))
	if err != nil {
		return PushTarget{}, fmt.Errorf("cannot decrypt stream key: %w", err)
	}
	pass, err := o.e.box.OpenString(o.cfg.SRTPassphraseEnc, SRTPassphraseAAD(o.ID))
	if err != nil {
		return PushTarget{}, fmt.Errorf("cannot decrypt SRT passphrase: %w", err)
	}
	if key != "" {
		switch o.cfg.Protocol {
		case "rtmp", "rtmps", "rtsp", "rtsps":
			k, q, _ := strings.Cut(key, "?") // keys like "name?auth=..." carry their own query
			u.Path = path.Join("/", u.Path, k)
			if q != "" {
				u.RawQuery = q
			}
		case "srt":
			q := u.Query()
			q.Set("streamid", key)
			u.RawQuery = q.Encode()
		}
	}
	return PushTarget{URL: u, Passphrase: pass, Output: o.cfg}, nil
}

func (o *Output) run(ctx context.Context) {
	in := o.in
	in.acquire()
	defer in.release()
	push := o.e.pushers[pushProto(o.cfg.Protocol)]
	maxBackoff := time.Duration(max(o.cfg.ReconnectMaxS, 1)) * time.Second
	backoff := time.Second
	reported := false
	for ctx.Err() == nil {
		o.setState("waiting", "")
		res, err := o.resolve(ctx, 0)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			o.setState("error", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		prog, plan := res.prog, res.plan
		o.mu.Lock()
		o.plan = &plan
		o.mu.Unlock()
		if !plan.OK() {
			o.setState("incompatible", plan.Incompatible)
			select {
			case <-ctx.Done():
			case <-res.sw.Changed():
			case <-prog.Done():
			}
			res.release()
			continue
		}
		target, err := o.target()
		if err != nil {
			res.release()
			o.setState("error", err.Error())
			return
		}
		r := prog.AddReader(core.ReaderOptions{Name: "push:" + o.ID, StartMode: core.StartFromGOP, Buffer: 4096})
		if r == nil {
			res.release()
			continue
		}
		o.mu.Lock()
		o.attempts++
		o.mu.Unlock()
		o.setState("connecting", "")
		started := time.Now()
		pctx, pcancel := context.WithCancel(ctx)
		lost := make(chan struct{})
		go in.watchSignal(pctx, pcancel, lost)
		err = push(pctx, target, r, prog.Tracks(), plan.Sel, func() {
			o.setState("live", "")
			backoff = time.Second
			reported = false
			o.e.event("destination.connected", events.Info, "output", o.ID, map[string]any{
				"name": o.cfg.Name, "protocol": o.cfg.Protocol, "host": target.URL.Host})
		})
		pcancel()
		r.Close()
		res.release()
		if ctx.Err() != nil {
			return
		}
		select {
		case <-lost:
			// The input has nothing on air: the connection was closed on purpose so the destination
			// (YouTube, Twitch…) ends the broadcast. Reconnect once the signal is back.
			o.setState("waiting", "signal lost: stream ended at the destination")
			o.e.event("destination.ended", events.Info, "output", o.ID, map[string]any{
				"name": o.cfg.Name, "protocol": o.cfg.Protocol, "host": target.URL.Host, "reason": "signal lost"})
			o.e.log.Info("push ended: signal lost", "output", o.cfg.Name)
			backoff, reported = time.Second, false
			continue
		default:
		}
		if err == nil {
			err = errors.New("connection closed")
		}
		if r.Dropped() > 0 {
			err = fmt.Errorf("%w (destination too slow: %d units dropped)", err, r.Dropped())
		}
		o.setState("retrying", err.Error())
		if !reported {
			o.e.event("destination.failed", events.Warning, "output", o.ID, map[string]any{
				"name": o.cfg.Name, "protocol": o.cfg.Protocol, "host": target.URL.Host, "error": err.Error()})
			reported = true
		}
		o.e.log.Warn("push failed", "output", o.cfg.Name, "err", err, "retry_in", backoff)
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// ── playback ────────────────────────────────────────────────────────────────

// Playback is an authorised viewer session on a pull output.
type Playback struct {
	Output  *Output
	Input   *Input
	Stream  *core.Stream
	Tracks  []*core.Track
	Plan    Plan
	once    sync.Once
	release func()
}

// Close releases the viewer's demand on the input.
func (p *Playback) Close() {
	p.once.Do(func() {
		p.Output.mu.Lock()
		p.Output.viewers--
		p.Output.mu.Unlock()
		p.release()
	})
}

// family maps a playback protocol to the output protocols it serves.
func family(proto string) string {
	switch proto {
	case "rtmps":
		return "rtmp"
	case "rtsps":
		return "rtsp"
	}
	return proto
}

// Play authorises a viewer and returns the stream to read. protocol is what the viewer
// connected with (rtmp, rtmps, rtsp, rtsps, srt, hls, llhls, whep).
func (e *Engine) Play(ctx context.Context, protocol, outputID, token string) (*Playback, error) {
	o := e.Output(outputID)
	if o == nil || o.cfg.Mode != "pull" || family(o.cfg.Protocol) != family(protocol) {
		return nil, ErrNotFound
	}
	if !o.enabled() {
		return nil, ErrDisabled
	}
	if o.cfg.Access == "token" && !e.CheckToken(outputID, token) {
		return nil, ErrUnauthorized
	}
	in := o.in
	cfg := in.Config()
	wait := 3 * time.Second
	if demandDriven(cfg) {
		wait = time.Duration(cfg.OnDemandStartTimeoutMS) * time.Millisecond
	}
	if o.profile != nil || o.amap != nil {
		wait = max(wait, 20*time.Second) // a processor may need to start
	}
	res, err := o.resolve(ctx, wait)
	if err != nil {
		if errors.Is(err, ErrOffline) {
			return nil, ErrOffline
		}
		return nil, err
	}
	plan := res.plan
	if !plan.OK() {
		res.release()
		return nil, fmt.Errorf("%w: %s. %s", ErrIncompatible, plan.Incompatible, plan.Suggest)
	}
	o.mu.Lock()
	o.viewers++
	o.plan = &plan
	o.mu.Unlock()
	return &Playback{Output: o, Input: in, Stream: res.prog, Tracks: res.prog.Tracks(), Plan: plan, release: res.release}, nil
}

// PlaybackToken signs a token for a pull output: base64url(expiry || HMAC-SHA256[:16]).
func (e *Engine) PlaybackToken(outputID string, ttl time.Duration) (string, time.Time) {
	exp := time.Now().Add(ttl).Truncate(time.Second)
	buf := make([]byte, 8, 24)
	binary.BigEndian.PutUint64(buf, uint64(exp.Unix()))
	buf = append(buf, e.tokenMAC(outputID, buf[:8])...)
	return base64.RawURLEncoding.EncodeToString(buf), exp
}

// CheckToken verifies a playback token for an output.
func (e *Engine) CheckToken(outputID, token string) bool {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != 24 {
		return false
	}
	if time.Now().Unix() > int64(binary.BigEndian.Uint64(b[:8])) {
		return false
	}
	return hmac.Equal(b[8:], e.tokenMAC(outputID, b[:8]))
}

func (e *Engine) tokenMAC(outputID string, exp []byte) []byte {
	m := hmac.New(sha256.New, e.tokenKey)
	m.Write([]byte(outputID))
	m.Write([]byte{0})
	m.Write(exp)
	return m.Sum(nil)[:16]
}
