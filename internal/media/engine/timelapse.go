package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // timelapse daily hours work in minimal containers

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

// Timelapses save a still from an input on an interval. A still is made by decoding one keyframe
// that is already in the stream (no video is encoded and nothing decodes between captures), so the
// cost is one short ffmpeg run per frame. Captures always read the input itself, whatever profile
// the route has, so a timelapse never starts a transcode.

// TimelapseStatus is a timelapse's runtime state.
type TimelapseStatus struct {
	State       string `json:"state"` // capturing | waiting | scheduled | disabled | error
	Error       string `json:"error,omitempty"`
	LastAt      int64  `json:"last_capture_at,omitempty"`
	NextAt      int64  `json:"next_capture_at,omitempty"`
	EffectiveS  int    `json:"effective_interval_s,omitempty"` // when the GOP is longer than the interval
	SessionSave int    `json:"session_frames"`
}

type timelapse struct {
	e      *Engine
	cfg    *store.Timelapse
	in     *Input
	cancel context.CancelFunc
	done   chan struct{}
	now    chan chan error // capture-now requests

	mu      sync.Mutex
	st      TimelapseStatus
	lastKey time.Duration // PTS of the last keyframe used, to skip duplicates
	lastNTP time.Time
}

// TimelapseDir is where a timelapse keeps its frames.
func (e *Engine) TimelapseDir(id string) string { return filepath.Join(e.cfg.DataDir, "timelapse", id) }

func newTimelapse(e *Engine, cfg *store.Timelapse, in *Input) *timelapse {
	return &timelapse{e: e, cfg: cfg, in: in, now: make(chan chan error)}
}

func (t *timelapse) same(cfg *store.Timelapse, in *Input) bool {
	a, b := *t.cfg, *cfg
	a.UIPosition, b.UIPosition, a.UpdatedAt, b.UpdatedAt, a.Name, b.Name = nil, nil, 0, 0, "", ""
	return t.in == in && fmt.Sprint(a) == fmt.Sprint(b)
}

func (t *timelapse) start() {
	ctx, cancel := context.WithCancel(t.e.ctx)
	t.cancel, t.done = cancel, make(chan struct{})
	go func() {
		defer close(t.done)
		t.run(ctx)
	}()
}

func (t *timelapse) stop() {
	if t.cancel != nil {
		t.cancel()
		<-t.done
	}
}

func (t *timelapse) set(f func(*TimelapseStatus)) {
	t.mu.Lock()
	f(&t.st)
	t.mu.Unlock()
}

func (t *timelapse) status() TimelapseStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.st
}

// active reports whether now is inside the capture window and daily hours.
func activeAt(c *store.Timelapse, now time.Time) bool {
	ms := now.UnixMilli()
	if (c.StartAt != 0 && ms < c.StartAt) || (c.EndAt != 0 && ms >= c.EndAt) {
		return false
	}
	if c.DayStart == "" || c.DayEnd == "" {
		return true
	}
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		loc = time.UTC
	}
	l := now.In(loc)
	m := l.Hour()*60 + l.Minute()
	a, b := hhmm(c.DayStart), hhmm(c.DayEnd)
	if a <= b {
		return m >= a && m < b
	}
	return m >= a || m < b // overnight, e.g. 20:00–06:00
}

func hhmm(s string) int {
	h, m, _ := strings.Cut(s, ":")
	hi, _ := strconv.Atoi(h)
	mi, _ := strconv.Atoi(m)
	return hi*60 + mi
}

// ValidHHMM reports whether s is "HH:MM".
func ValidHHMM(s string) bool {
	h, m, ok := strings.Cut(s, ":")
	hi, err1 := strconv.Atoi(h)
	mi, err2 := strconv.Atoi(m)
	return ok && len(m) == 2 && err1 == nil && err2 == nil && hi >= 0 && hi < 24 && mi >= 0 && mi < 60
}

func (t *timelapse) run(ctx context.Context) {
	c := t.cfg
	interval := time.Duration(c.IntervalS) * time.Second
	// Hold the input open while capturing often; for long intervals with an on-demand input,
	// connect only around each capture.
	perCapture := demandDriven(t.in.Config()) && interval >= time.Minute
	held := false
	defer func() {
		if held {
			t.in.release()
		}
	}()
	go t.retention(ctx)
	for {
		now := time.Now()
		next := now.Truncate(interval).Add(interval) // frames land on round times
		on := activeAt(c, now)
		if !on && held {
			t.in.release()
			held = false
		}
		if on && !perCapture && !held {
			t.in.acquire()
			held = true
		}
		t.set(func(s *TimelapseStatus) {
			s.NextAt = next.UnixMilli()
			if !on {
				s.State, s.Error = "scheduled", ""
			}
		})
		var reply chan error
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
			if !activeAt(c, time.Now()) {
				continue
			}
		case reply = <-t.now:
		}
		if perCapture || !held {
			t.in.acquire()
		}
		err := t.capture(ctx, min(max(interval, 5*time.Second), 25*time.Second))
		if perCapture || !held {
			t.in.release()
		}
		if reply != nil {
			reply <- err
		}
		if ctx.Err() != nil {
			return
		}
	}
}

var errNoSignal = errors.New("no signal")

// capture saves one still from the input's current program.
func (t *timelapse) capture(ctx context.Context, budget time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	err := t.captureOnce(ctx)
	switch {
	case err == nil:
	case errors.Is(err, errNoSignal) || errors.Is(err, context.DeadlineExceeded):
		t.set(func(s *TimelapseStatus) { s.State, s.Error = "waiting", "no signal: frame skipped" })
	default:
		t.set(func(s *TimelapseStatus) { s.State, s.Error = "error", err.Error() })
		t.e.log.Warn("timelapse capture", "timelapse", t.cfg.Name, "err", err)
	}
	return err
}

func (t *timelapse) captureOnce(ctx context.Context) error {
	prog, err := t.in.sw.WaitProgram(ctx, true)
	if err != nil {
		return errNoSignal
	}
	tracks := prog.Tracks()
	vi := -1
	for i, tr := range tracks {
		if tr.Kind == core.Video {
			vi = i
			break
		}
	}
	if vi < 0 {
		return errors.New("the input has no video")
	}
	r := prog.AddReader(core.ReaderOptions{Name: "timelapse:" + t.cfg.ID, StartMode: core.StartFromGOP, Buffer: 1024})
	if r == nil {
		return errNoSignal
	}
	defer r.Close()
	var key *core.Unit
	t.mu.Lock()
	lastKey, lastNTP := t.lastKey, t.lastNTP
	t.mu.Unlock()
	for key == nil {
		select {
		case <-ctx.Done():
			return errNoSignal
		case <-r.Done():
			return errNoSignal
		case u := <-r.C():
			if u.Track != vi || !u.Key {
				continue
			}
			if !lastNTP.IsZero() && (u.PTS == lastKey || !u.NTP.After(lastNTP)) {
				continue // the cached keyframe was used last time: wait for a new one
			}
			key = u
		}
	}
	tr := r.Tracks()[vi]
	data := withParams(tr, key.Data)
	var ts bytes.Buffer
	o, err := mux.NewTSOut(&ts, []*core.Track{tr}, []int{0}, 64*1024)
	if err != nil {
		return err
	}
	u := *key
	u.Track, u.Data = 0, data
	if err := o.Write(&u); err != nil {
		return err
	}

	when := time.Now()
	if !key.NTP.IsZero() {
		when = key.NTP
	}
	c := t.cfg
	sw, sh := tr.Resolution()
	w, h := sw, sh
	if c.Width > 0 && c.Width < sw && sw > 0 {
		w = c.Width &^ 1
		h = int(float64(sh)*float64(w)/float64(sw)+0.5) &^ 1
	}
	rel := filepath.Join(when.UTC().Format("20060102"), when.UTC().Format("150405.000")+"."+extFor(c.Format))
	dir := t.e.TimelapseDir(c.ID)
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".tmp"
	args := []string{"-hide_banner", "-loglevel", "error", "-f", "mpegts", "-i", "pipe:0", "-frames:v", "1", "-an"}
	if w != sw {
		args = append(args, "-vf", fmt.Sprintf("scale=%d:%d:flags=lanczos", w, h))
	}
	args = append(args, stillCodecArgs(c.Format, c.Quality)...)
	args = append(args, "-f", "image2", "-update", "1", "-y", tmp)
	cmd := lowPriority(ctx, t.e.cfg.FFmpeg, args)
	cmd.Stdin = &ts
	stderr := &tailBuffer{max: 2048}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		os.Remove(tmp)
		if ctx.Err() != nil {
			return errNoSignal
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("ffmpeg: %s", lastLine(msg))
	}
	fi, err := os.Stat(tmp)
	if err != nil || fi.Size() == 0 {
		os.Remove(tmp)
		return errors.New("ffmpeg wrote no image")
	}
	if err := os.Rename(tmp, full); err != nil {
		return err
	}
	f := &store.TimelapseFrame{CapturedAt: when.UnixMilli(), Path: filepath.ToSlash(rel), Bytes: fi.Size(), Width: w, Height: h}
	if err := t.e.st.AddTimelapseFrame(context.Background(), c.ID, f); err != nil {
		os.Remove(full)
		return err
	}
	gap := time.Duration(0)
	if !lastNTP.IsZero() {
		gap = when.Sub(lastNTP)
	}
	t.mu.Lock()
	t.lastKey, t.lastNTP = key.PTS, when
	t.st.State, t.st.Error, t.st.LastAt = "capturing", "", f.CapturedAt
	t.st.SessionSave++
	t.st.EffectiveS = 0
	if gap > time.Duration(c.IntervalS)*time.Second+time.Second {
		t.st.EffectiveS = int(gap.Round(time.Second) / time.Second) // the GOP is longer than the interval
	}
	t.mu.Unlock()
	return nil
}

// withParams puts the track's parameter sets in front of a keyframe that does not carry them
// (RTMP sends them once, out of band), so a decoder can start on this frame alone.
func withParams(tr *core.Track, data [][]byte) [][]byte {
	has := false
	for _, n := range data {
		if len(n) == 0 {
			continue
		}
		switch tr.Codec {
		case core.H264:
			has = has || n[0]&0x1f == 7
		case core.H265:
			has = has || (n[0]>>1)&0x3f == 33
		}
	}
	if has {
		return data
	}
	var out [][]byte
	if tr.Codec == core.H265 && len(tr.VPS) > 0 {
		out = append(out, tr.VPS)
	}
	for _, p := range [][]byte{tr.SPS, tr.PPS} {
		if len(p) > 0 {
			out = append(out, p)
		}
	}
	return append(out, data...)
}

func extFor(format string) string {
	switch format {
	case "png":
		return "png"
	case "webp":
		return "webp"
	}
	return "jpg"
}

func stillCodecArgs(format string, quality int) []string {
	switch format {
	case "png":
		return []string{"-c:v", "png", "-compression_level", "6"}
	case "webp":
		return []string{"-c:v", "libwebp", "-quality", strconv.Itoa(quality)}
	}
	q := 2 + (100-quality)*29/99 // mjpeg qscale: 2 (best) … 31
	return []string{"-c:v", "mjpeg", "-q:v", strconv.Itoa(q), "-pix_fmt", "yuvj420p"}
}

func lastLine(s string) string {
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// retention deletes frames older than keep_days once an hour.
func (t *timelapse) retention(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if days := t.cfg.KeepDays; days > 0 {
			cut := time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
			paths, err := t.e.st.DeleteTimelapseFramesBefore(ctx, t.cfg.ID, cut)
			if err == nil {
				dir := t.e.TimelapseDir(t.cfg.ID)
				for _, p := range paths {
					os.Remove(filepath.Join(dir, filepath.FromSlash(p)))
				}
				removeEmptyDirs(dir)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func removeEmptyDirs(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() {
			os.Remove(filepath.Join(dir, e.Name())) // fails unless empty
		}
	}
}

// ── engine API ──────────────────────────────────────────────────────────────

// TimelapseStatus returns a timelapse's runtime state.
func (e *Engine) TimelapseStatus(id string) TimelapseStatus {
	e.mu.Lock()
	t := e.timelapses[id]
	e.mu.Unlock()
	if t == nil {
		return TimelapseStatus{State: "disabled"}
	}
	return t.status()
}

// CaptureNow saves a frame immediately.
func (e *Engine) CaptureNow(ctx context.Context, id string) error {
	e.mu.Lock()
	t := e.timelapses[id]
	e.mu.Unlock()
	if t == nil {
		return errors.New("the timelapse is disabled")
	}
	reply := make(chan error, 1)
	select {
	case t.now <- reply:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(10 * time.Second):
		return errors.New("busy capturing: try again")
	}
	select {
	case err := <-reply:
		if errors.Is(err, errNoSignal) {
			return errors.New("no signal: the input is not live")
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TimelapseToken signs image URLs for a timelapse (the dashboard puts them in <img> tags).
func (e *Engine) TimelapseToken(id string, ttl time.Duration) (string, time.Time) {
	return e.PlaybackToken("tl:"+id, ttl)
}

// CheckTimelapseToken verifies a timelapse image token.
func (e *Engine) CheckTimelapseToken(id, token string) bool { return e.CheckToken("tl:"+id, token) }

// reconcileTimelapses starts, restarts and stops timelapse runners. Called with e.mu held; returns
// the runners to stop and start once the lock is released.
func (e *Engine) reconcileTimelapsesLocked(tls []*store.Timelapse, routeByID map[string]*store.Route) (stop, start []*timelapse) {
	want := map[string]bool{}
	for _, c := range tls {
		r := routeByID[c.RouteID]
		if r == nil || !c.Enabled {
			continue
		}
		in := e.inputs[r.InputID]
		if in == nil {
			continue
		}
		want[c.ID] = true
		cur := e.timelapses[c.ID]
		if cur != nil && cur.same(c, in) {
			continue
		}
		if cur != nil {
			stop = append(stop, cur)
		}
		t := newTimelapse(e, c, in)
		e.timelapses[c.ID] = t
		start = append(start, t)
	}
	for id, t := range e.timelapses {
		if !want[id] {
			delete(e.timelapses, id)
			stop = append(stop, t)
		}
	}
	return stop, start
}

// sweepTimelapseFiles removes frame folders and export files whose timelapse is gone (deleting a
// route or input removes the rows through foreign keys, not the files).
func (e *Engine) sweepTimelapseFiles(tls []*store.Timelapse) {
	keep := map[string]bool{}
	for _, t := range tls {
		keep[t.ID] = true
	}
	root := filepath.Join(e.cfg.DataDir, "timelapse")
	if ents, err := os.ReadDir(root); err == nil {
		for _, d := range ents {
			if d.IsDir() && !keep[d.Name()] {
				os.RemoveAll(filepath.Join(root, d.Name()))
			}
		}
	}
	xs, err := e.st.ListTimelapseExports(context.Background(), "")
	if err != nil {
		return
	}
	known := map[string]bool{}
	for _, x := range xs {
		known[x.ID] = true
	}
	dir := filepath.Join(e.cfg.DataDir, "timelapse-exports")
	if ents, err := os.ReadDir(dir); err == nil {
		for _, f := range ents {
			id := strings.SplitN(f.Name(), ".", 2)[0]
			if !known[id] {
				os.Remove(filepath.Join(dir, f.Name()))
			}
		}
	}
}
