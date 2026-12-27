// Package engine is the runtime half of the router: it applies the desired state in the
// database (inputs, routes, outputs) to live switchers, pullers and push sessions, and it
// authorises every publish and play request that the protocol servers receive.
package engine

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/secrets"
	"signalmedia.live/encoroute/internal/store"
	"signalmedia.live/encoroute/internal/ws"
)

// Config holds what the engine needs to build URLs and run generators.
type Config struct {
	Domain      string // public host name for media URLs
	PublicURL   string // https://host for WHIP/WHEP/HLS
	RTMPAddr    string
	RTMPSAddr   string
	RTSPAddr    string
	RTSPSAddr   string
	SRTAddr     string
	DataDir     string
	StorageRoot string // root for local storage targets
	FFmpeg      string
}

// PullFunc connects to a remote source and feeds it into attach until the connection ends.
type PullFunc func(ctx context.Context, u *url.URL, in *store.Input, attach AttachFunc) error

// AttachFunc registers a source's tracks with the input's switcher.
type AttachFunc func(tracks []*core.Track) (*core.Source, error)

// PushTarget is a resolved push destination.
type PushTarget struct {
	URL        *url.URL // full URL including the stream key / stream id
	Passphrase string   // SRT
	Output     *store.Output
}

// PushFunc sends a stream to a destination until it fails or ctx ends. connected is called once
// the session is established.
type PushFunc func(ctx context.Context, t PushTarget, r *core.Reader, tracks []*core.Track, sel []int, connected func()) error

// Engine is the media router runtime.
type Engine struct {
	cfg Config
	st  *store.Store
	box *secrets.Box
	bus *events.Bus
	hub *ws.Hub
	log *slog.Logger

	tokenKey []byte
	pullers  map[string]PullFunc
	pushers  map[string]PushFunc
	tests    *testSources
	slates   *slates
	caps     capsProbe

	uploadKick chan struct{}

	ctx    context.Context
	cancel context.CancelFunc

	recMu      sync.Mutex // serialises Reconcile
	mu         sync.Mutex
	inputs     map[string]*Input
	outputs    map[string]*Output
	procs      map[string]*Processor
	preview    map[string]*Output // dashboard previews, keyed by preview id
	timelapses map[string]*timelapse
	exportSem  chan struct{} // one timelapse export at a time

	mediaSem  chan struct{} // one media preparation at a time
	mediaProg sync.Map      // media id → preparation progress (0–1)
	playMu    sync.Mutex
	players   map[string]*player // file input id → playback state
	mixes     map[string]*mixFeed
}

// New creates an engine. Register protocol clients before Start.
func New(cfg Config, st *store.Store, box *secrets.Box, bus *events.Bus, hub *ws.Hub, log *slog.Logger) *Engine {
	if cfg.FFmpeg == "" {
		cfg.FFmpeg = "ffmpeg"
	}
	e := &Engine{cfg: cfg, st: st, box: box, bus: bus, hub: hub, log: log,
		tokenKey: box.Derive("encoroute/playback-token/v1", 32),
		pullers:  map[string]PullFunc{}, pushers: map[string]PushFunc{},
		inputs: map[string]*Input{}, outputs: map[string]*Output{}, procs: map[string]*Processor{}, preview: map[string]*Output{},
		timelapses: map[string]*timelapse{}, exportSem: make(chan struct{}, 1),
		mediaSem: make(chan struct{}, 1), players: map[string]*player{}, mixes: map[string]*mixFeed{},
		uploadKick: make(chan struct{}, 1)}
	e.tests = newTestSources(e)
	e.slates = newSlates(e)
	return e
}

// RegisterPull adds a client for pulling a protocol (rtmp, rtsp, srt, hls, ...).
func (e *Engine) RegisterPull(protocol string, f PullFunc) { e.pullers[protocol] = f }

// RegisterPush adds a client for pushing a protocol.
func (e *Engine) RegisterPush(protocol string, f PushFunc) { e.pushers[protocol] = f }

// Config returns the engine configuration.
func (e *Engine) Config() Config { return e.cfg }

// Start loads the desired state and begins the stats loop.
func (e *Engine) Start(ctx context.Context) error {
	e.ctx, e.cancel = context.WithCancel(ctx)
	if err := e.st.FailUnfinishedRecordings(ctx); err != nil {
		return err
	}
	if err := e.st.FailUnfinishedExports(ctx); err != nil {
		return err
	}
	if err := e.st.FailUnfinishedMedia(ctx); err != nil {
		return err
	}
	e.cleanMediaIncoming()
	if err := e.EnsureBuiltinSlate(ctx); err != nil {
		e.log.Warn("builtin slate", "err", err)
	}
	go e.Capabilities() // probe hardware encoders in the background
	if err := e.Reconcile(e.ctx); err != nil {
		return err
	}
	go e.statsLoop()
	go e.uploadLoop()
	go e.archiveJanitor()
	return nil
}

// Stop ends every session.
func (e *Engine) Stop() {
	if e.cancel != nil {
		e.cancel()
	}
	e.mu.Lock()
	ins := make([]*Input, 0, len(e.inputs))
	for _, in := range e.inputs {
		ins = append(ins, in)
	}
	outs := make([]*Output, 0, len(e.outputs))
	for _, o := range e.outputs {
		outs = append(outs, o)
	}
	tls := make([]*timelapse, 0, len(e.timelapses))
	for _, t := range e.timelapses {
		tls = append(tls, t)
	}
	e.mu.Unlock()
	for _, t := range tls {
		t.stop()
	}
	for _, o := range outs {
		o.stop()
	}
	for _, in := range ins {
		in.shutdown()
	}
}

func (e *Engine) event(typ, severity, entityType, entityID string, payload any) {
	if _, err := e.bus.Publish(context.Background(), events.Event{Type: typ, Severity: severity,
		EntityType: entityType, EntityID: entityID, Payload: payload}); err != nil {
		e.log.Warn("event publish failed", "type", typ, "err", err)
	}
}

// Reconcile applies the database state to the runtime. It is idempotent and cheap; the API
// calls it after every change.
func (e *Engine) Reconcile(ctx context.Context) error {
	e.recMu.Lock()
	defer e.recMu.Unlock()
	ins, err := e.st.ListInputs(ctx)
	if err != nil {
		return err
	}
	routes, err := e.st.ListRoutes(ctx, "")
	if err != nil {
		return err
	}
	profs, err := e.st.ListProfiles(ctx)
	if err != nil {
		return err
	}
	profByID := map[string]*store.Profile{}
	for _, p := range profs {
		profByID[p.ID] = p
	}
	outs, err := e.st.ListOutputs(ctx, "")
	if err != nil {
		return err
	}
	tls, err := e.st.ListTimelapses(ctx)
	if err != nil {
		return err
	}

	wantIn := map[string]*store.Input{}
	for _, in := range ins {
		wantIn[in.ID] = in
	}
	routeByID := map[string]*store.Route{}
	for _, r := range routes {
		routeByID[r.ID] = r
	}

	e.mu.Lock()
	var removed []*Input
	for id, rt := range e.inputs {
		if _, ok := wantIn[id]; !ok {
			delete(e.inputs, id)
			removed = append(removed, rt)
		}
	}
	var created, changed []*Input
	for _, cfg := range ins {
		if rt, ok := e.inputs[cfg.ID]; ok {
			if rt.update(cfg) {
				changed = append(changed, rt)
			}
		} else {
			rt := newInput(e, cfg)
			e.inputs[cfg.ID] = rt
			created = append(created, rt)
		}
	}

	wantOut := map[string]bool{}
	var stopOut, startOut []*Output
	for _, o := range outs {
		r := routeByID[o.RouteID]
		if r == nil {
			continue
		}
		in := e.inputs[r.InputID]
		if in == nil {
			continue
		}
		wantOut[o.ID] = true
		prof := profByID[r.ProfileID]
		cur := e.outputs[o.ID]
		if cur != nil && cur.same(o, r, prof, in) {
			continue
		}
		if cur != nil {
			stopOut = append(stopOut, cur)
		}
		no := newOutput(e, o, r, prof, in)
		e.outputs[o.ID] = no
		startOut = append(startOut, no)
	}
	for id, o := range e.outputs {
		if !wantOut[id] {
			delete(e.outputs, id)
			stopOut = append(stopOut, o)
		}
	}
	stopTL, startTL := e.reconcileTimelapsesLocked(tls, routeByID)
	e.mu.Unlock()

	for _, t := range stopTL {
		t.stop()
	}
	for _, o := range stopOut {
		o.stop()
	}
	for _, in := range removed {
		in.shutdown()
		// The input was deleted: its DVR window goes too. Recordings and archived chunks hold their
		// own hard links or copies, so they are unaffected.
		os.RemoveAll(filepath.Join(e.cfg.DataDir, "dvr", in.ID))
	}
	for _, in := range changed {
		in.apply()
	}
	for _, in := range created {
		in.apply()
	}
	for _, o := range startOut {
		o.start()
	}
	for _, t := range startTL {
		t.start()
	}
	go e.sweepTimelapseFiles(tls)
	return nil
}

// Input returns the runtime for an input id.
func (e *Engine) Input(id string) *Input {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.inputs[id]
}

// Output returns the runtime for an output id.
func (e *Engine) Output(id string) *Output {
	e.mu.Lock()
	defer e.mu.Unlock()
	if o := e.outputs[id]; o != nil {
		return o
	}
	return e.previewLocked(id)
}

// ErrNotFound and friends are returned to protocol servers, which map them to protocol errors.
var (
	ErrNotFound     = errors.New("not found")
	ErrUnauthorized = errors.New("unauthorized")
	ErrDisabled     = errors.New("disabled")
	ErrOffline      = errors.New("input is offline")
	ErrIncompatible = errors.New("incompatible")
	// ErrProcessing: the audio conversion or transcode this output needs could not start.
	ErrProcessing = errors.New("processing unavailable")
)

// statsLoop publishes per-input telemetry every second.
func (e *Engine) statsLoop() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-t.C:
		}
		e.mu.Lock()
		ins := make([]*Input, 0, len(e.inputs))
		for _, in := range e.inputs {
			ins = append(ins, in)
		}
		e.mu.Unlock()
		for _, in := range ins {
			if st := in.sample(); st != nil && e.hub != nil {
				e.hub.Publish("stream:"+in.ID, "stats", st)
			}
		}
	}
}

func atoiDefault(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}
