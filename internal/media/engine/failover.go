package engine

import (
	"context"
	"fmt"
	"time"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/store"
)

// Failover (ARCHITECTURE §3.4). Once an input with a backup or slate has been live, a watchdog
// moves the program to the backup input or the slate when the primary stops delivering media,
// and back to the primary (on its keyframe) once it has been healthy for restore_after_ms.
// Every switch is passthrough: the backup is relayed as-is and the slate replays a clip that was
// conformed to the primary's format ahead of time.

// FailoverStatus is part of an input's telemetry.
type FailoverStatus struct {
	Armed  bool   `json:"armed"`
	OnAir  string `json:"on_air"`           // primary | backup | slate | none
	Manual string `json:"manual,omitempty"` // a forced source set through the API
	Reason string `json:"reason,omitempty"`
	Since  int64  `json:"since,omitempty"`
	Slate  string `json:"slate,omitempty"` // ready | preparing | error message
}

type failover struct {
	armed    bool
	cancel   context.CancelFunc // watchdog
	onAir    string
	manual   string
	reason   string
	since    time.Time
	alt      *core.Source
	altStop  context.CancelFunc
	altDone  chan struct{}
	backup   *Input // held (acquired) while failed over
	params   *conformParams
	retireAt time.Time // when to stop the alt source after a restore
	retiring *core.Source
	retStop  context.CancelFunc
}

func failoverConfigured(c *store.Input) bool {
	return c.Enabled && c.FailoverEnabled && (c.BackupInputID != "" || c.SlateID != "")
}

// armLocked starts the watchdog. Called when the primary goes live.
func (in *Input) armLocked() {
	if in.fo.armed || !failoverConfigured(in.cfg) || in.closed {
		return
	}
	ctx, cancel := context.WithCancel(in.e.ctx)
	in.fo.armed, in.fo.cancel, in.fo.onAir = true, cancel, "primary"
	go in.watchdog(ctx)
}

// disarm stops failover and takes any backup or slate off air (the input is stopping on purpose).
func (in *Input) disarm() {
	in.mu.Lock()
	f := &in.fo
	if !f.armed {
		in.mu.Unlock()
		return
	}
	f.cancel()
	alt, stop, done, bk := f.alt, f.altStop, f.altDone, f.backup
	rs, rstop := f.retiring, f.retStop
	*f = failover{params: f.params}
	in.mu.Unlock()
	if stop != nil {
		stop()
		<-done
	}
	if alt != nil {
		alt.Detach()
	}
	if rstop != nil {
		rstop()
		rs.Detach()
	}
	if bk != nil {
		bk.release()
	}
}

// learnFormat records the primary's format once its program is ready and prepares the slate.
func (in *Input) learnFormat(ctx context.Context, src *core.Source) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		if a, _ := in.sw.Active(); a == src {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-in.sw.Changed():
		}
	}
	prog, _ := in.sw.Program()
	if prog == nil || waitReady(ctx, prog, 15*time.Second) != nil {
		return
	}
	time.Sleep(1500 * time.Millisecond) // let the frame-rate estimate settle
	p, ok := paramsFor(prog.Tracks(), in.e.statsFPS(prog))
	if !ok {
		return
	}
	in.mu.Lock()
	in.fo.params = &p
	slate := in.cfg.SlateID
	in.mu.Unlock()
	if slate != "" {
		in.e.slates.ensure(slate, p)
	}
}

func (in *Input) watchdog(ctx context.Context) {
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		in.checkFailover("")
	}
}

// checkFailover evaluates the state machine. reason, if set, forces a failover check now.
func (in *Input) checkFailover(reason string) {
	in.mu.Lock()
	f := &in.fo
	if !f.armed {
		in.mu.Unlock()
		return
	}
	cfg := in.cfg
	timeout := time.Duration(max(cfg.FailoverTimeoutMS, 200)) * time.Millisecond
	restore := time.Duration(max(cfg.RestoreAfterMS, 0)) * time.Millisecond
	p := in.primary
	healthy := p != nil && !p.Gone() && !p.FirstKey().IsZero() && time.Since(p.LastWrite()) < timeout
	var retire *core.Source
	var retStop context.CancelFunc
	if f.retiring != nil {
		if a, _ := in.sw.Active(); a != f.retiring || time.Now().After(f.retireAt) {
			retire, retStop = f.retiring, f.retStop
			f.retiring, f.retStop = nil, nil
		}
	}
	altEnded := false
	if f.altDone != nil {
		select {
		case <-f.altDone:
			altEnded = true
		default:
		}
	}
	action := ""
	switch {
	case f.manual == "slate" && f.onAir != "slate":
		action = "slate"
	case f.manual == "backup" && f.onAir != "backup":
		action = "backup"
	case f.manual != "":
		// held on the forced source
	case f.onAir == "primary":
		if !healthy {
			action = "fail"
			if reason == "" {
				reason = "no media for " + timeout.String()
				if p == nil || p.Gone() {
					reason = "primary disconnected"
				}
			}
		}
	default: // backup, slate or none
		if healthy && time.Since(maxTime(in.primaryAt, p.FirstKey())) >= restore {
			action = "restore"
		} else if f.onAir == "backup" && altEnded {
			action = "fail"
			reason = "backup ended"
		} else if f.onAir != "backup" && cfg.BackupInputID != "" && in.backupLive(cfg.BackupInputID) {
			action = "backup"
		} else if f.onAir == "none" && cfg.SlateID != "" && f.params != nil {
			action = "slate" // the slate became ready
		}
	}
	in.mu.Unlock()
	if retStop != nil {
		retStop()
		retire.Detach()
	}
	switch action {
	case "fail":
		in.failTo("", reason)
	case "backup":
		in.failTo("backup", firstNonEmpty(reason, "backup available"))
	case "slate":
		in.failTo("slate", firstNonEmpty(reason, "switched to slate"))
	case "restore":
		in.restore()
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (in *Input) backupLive(id string) bool {
	b := in.e.Input(id)
	if b == nil || b == in {
		return false
	}
	_, live := b.sw.Program()
	return live
}

// failTo moves the program to the backup (if live) or the slate. want forces one of them.
func (in *Input) failTo(want, reason string) {
	in.mu.Lock()
	f := &in.fo
	if !f.armed {
		in.mu.Unlock()
		return
	}
	cfg := in.cfg
	from := f.onAir
	oldAlt, oldStop, oldDone := f.alt, f.altStop, f.altDone
	f.alt, f.altStop, f.altDone = nil, nil, nil
	params := f.params
	needBackup := cfg.BackupInputID != "" && want != "slate"
	held := f.backup
	in.mu.Unlock()

	// Hold the backup while failed over, so an on-demand backup source starts now.
	var bk *Input
	if needBackup {
		bk = in.e.Input(cfg.BackupInputID)
		if bk == in {
			bk = nil
		}
		if bk != nil && held != bk {
			bk.acquire()
		}
	}
	if held != nil && held != bk {
		held.release()
	}

	to := "none"
	var src *core.Source
	var ctx context.Context
	var cancel context.CancelFunc
	var done chan struct{}
	if bk != nil {
		if prog, live := bk.sw.Program(); live && prog != nil {
			ctx, cancel = context.WithCancel(in.e.ctx)
			done = make(chan struct{})
			src = in.sw.Add("backup", prog.Tracks())
			go func() {
				defer close(done)
				relay(ctx, prog, src)
			}()
			to = "backup"
		}
	}
	slateErr := ""
	if src == nil && cfg.SlateID != "" && want != "backup" {
		if params == nil {
			slateErr = "the primary's format is not known yet"
		} else if clip, err := in.e.slates.get(cfg.SlateID, *params); err != nil {
			slateErr = err.Error()
			in.e.slates.ensure(cfg.SlateID, *params)
		} else {
			ctx, cancel = context.WithCancel(in.e.ctx)
			done = make(chan struct{})
			src = in.sw.Add("slate", clip.tracks)
			go func() {
				defer close(done)
				clip.play(ctx, src)
			}()
			to = "slate"
		}
	}
	if src != nil {
		in.sw.Activate(src)
	}

	in.mu.Lock()
	f.alt, f.altStop, f.altDone = src, cancel, done
	f.backup = bk
	changed := f.onAir != to
	f.onAir, f.reason = to, reason
	if changed {
		f.since = time.Now()
	}
	in.mu.Unlock()

	// The previous alternative stays on air until the new one's keyframe; then it stops.
	if oldStop != nil {
		go func() {
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
		wait:
			for {
				ch := in.sw.Changed()
				if a, _ := in.sw.Active(); a != oldAlt {
					break
				}
				select {
				case <-deadline.C:
					break wait
				case <-ch:
				}
			}
			oldStop()
			<-oldDone
			oldAlt.Detach()
		}()
	}
	if changed {
		payload := map[string]any{"from": from, "to": to, "reason": reason}
		if slateErr != "" {
			payload["slate_error"] = slateErr
		}
		sev := events.Warning
		if to == "none" {
			sev = events.Critical
		}
		in.e.event("stream.failover_triggered", sev, "input", in.ID, payload)
		in.e.log.Warn("failover", "input", cfg.Slug, "from", from, "to", to, "reason", reason, "slate_error", slateErr)
	}
}

// restore puts the primary back on air at its next keyframe.
func (in *Input) restore() {
	in.mu.Lock()
	f := &in.fo
	p := in.primary
	if !f.armed || p == nil {
		in.mu.Unlock()
		return
	}
	from, since := f.onAir, f.since
	alt, stop, bk := f.alt, f.altStop, f.backup
	f.alt, f.altStop, f.altDone, f.backup = nil, nil, nil, nil
	f.onAir, f.reason, f.since = "primary", "", time.Now()
	if alt != nil {
		f.retiring, f.retStop, f.retireAt = alt, stop, time.Now().Add(10*time.Second)
	}
	in.mu.Unlock()
	in.sw.Activate(p)
	if bk != nil {
		bk.release()
	}
	in.e.event("stream.restored", events.Info, "input", in.ID, map[string]any{
		"from": from, "outage_s": int(time.Since(since).Seconds())})
	in.e.log.Info("primary restored", "input", in.cfg.Slug, "from", from)
}

// relay copies a backup input's program into this input's switcher.
func relay(ctx context.Context, prog *core.Stream, src *core.Source) {
	r := prog.AddReader(core.ReaderOptions{Name: "failover-relay", StartMode: core.StartFromGOP, Buffer: 2048})
	if r == nil {
		return
	}
	defer r.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.Done():
			return
		case u := <-r.C():
			src.Write(u)
		}
	}
}

// SetManualSource forces the program to "slate" or "backup", or returns control to the
// automatic state machine ("auto"), which restores the primary at once if it is healthy.
func (in *Input) SetManualSource(to string) error {
	in.mu.Lock()
	cfg := in.cfg
	switch to {
	case "slate":
		if cfg.SlateID == "" {
			in.mu.Unlock()
			return fmt.Errorf("this input has no slate")
		}
	case "backup":
		if cfg.BackupInputID == "" {
			in.mu.Unlock()
			return fmt.Errorf("this input has no backup input")
		}
	case "auto", "primary":
		to = ""
	default:
		in.mu.Unlock()
		return fmt.Errorf("to must be slate, backup or auto")
	}
	if !in.fo.armed {
		if to == "" {
			in.mu.Unlock()
			return nil
		}
		if !failoverConfigured(cfg) {
			in.mu.Unlock()
			return fmt.Errorf("failover is not configured")
		}
		in.armLocked()
	}
	in.fo.manual = to
	in.mu.Unlock()
	if to == "" {
		// Skip the restore delay: the operator asked for the primary.
		in.mu.Lock()
		p := in.primary
		healthy := p != nil && !p.Gone() && !p.FirstKey().IsZero()
		onAir := in.fo.onAir
		in.mu.Unlock()
		if healthy && onAir != "primary" {
			in.restore()
		}
		return nil
	}
	in.checkFailover("manual switch to " + to)
	return nil
}

func (in *Input) failoverStatusLocked() *FailoverStatus {
	c := in.cfg
	if !failoverConfigured(c) && !in.fo.armed {
		return nil
	}
	f := in.fo
	st := &FailoverStatus{Armed: f.armed, OnAir: f.onAir, Manual: f.manual, Reason: f.reason}
	if !f.armed {
		st.OnAir = ""
	}
	if !f.since.IsZero() {
		st.Since = f.since.UnixMilli()
	}
	if c.SlateID != "" {
		switch {
		case f.params == nil:
			st.Slate = "waiting for the primary's format"
		default:
			file := in.e.slates.file(c.SlateID, *f.params)
			in.e.slates.mu.Lock()
			_, running := in.e.slates.jobs[file]
			errMsg := in.e.slates.errs[file]
			in.e.slates.mu.Unlock()
			switch {
			case running:
				st.Slate = "preparing"
			case errMsg != "":
				st.Slate = "error: " + errMsg
			default:
				st.Slate = "ready"
			}
		}
	}
	return st
}

// signalLostGrace is how long an input may have nothing on air before its push outputs close
// their connections, so a short drop (an encoder reconnecting) does not end the broadcast.
const signalLostGrace = 5 * time.Second

// watchSignal closes lost and calls stop when the input has had nothing on air (no primary,
// backup or slate) for the grace period. With fallback on, the grace also covers the failover
// timeout, so the backup or slate gets the chance to take over first.
func (in *Input) watchSignal(ctx context.Context, stop context.CancelFunc, lost chan struct{}) {
	var since time.Time
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if a, _ := in.sw.Active(); a != nil {
			since = time.Time{}
			continue
		}
		if since.IsZero() {
			since = time.Now()
		}
		in.mu.Lock()
		grace := signalLostGrace
		if failoverConfigured(in.cfg) {
			grace = max(grace, time.Duration(in.cfg.FailoverTimeoutMS)*time.Millisecond+3*time.Second)
		}
		in.mu.Unlock()
		if time.Since(since) >= grace {
			close(lost)
			stop()
			return
		}
	}
}
