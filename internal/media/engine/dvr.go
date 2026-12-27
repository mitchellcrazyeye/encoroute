package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

// DVR ring (ARCHITECTURE §3.7). While an input has DVR or recording enabled, its program is cut
// into ~2 s MPEG-TS segments that start on keyframes: /data/dvr/{input}/{epoch}/{seq}.ts, with an
// index (index.jsonl). Recordings hard-link segments (no second write), clips remux a range of
// them, and /hls/{input}/dvr.m3u8 plays the window with scrubbing. Nothing is encoded.

const segTarget = 2 * time.Second

// DVRStatus is part of an input's telemetry.
type DVRStatus struct {
	Enabled    bool     `json:"enabled"`
	Running    bool     `json:"running"`
	WindowS    int      `json:"window_s"`
	Segments   int      `json:"segments"`
	OldestAt   int64    `json:"oldest_at,omitempty"`
	NewestAt   int64    `json:"newest_at,omitempty"`
	Bytes      int64    `json:"bytes"`
	Recordings []string `json:"recordings,omitempty"` // active recording ids
	Error      string   `json:"error,omitempty"`
}

type dvrSeg struct {
	Seq   int     `json:"seq"`
	Epoch string  `json:"epoch"`
	Start int64   `json:"start"` // unix ms of the first unit
	Dur   int64   `json:"dur"`   // ms
	Bytes int64   `json:"bytes"`
	Disc  bool    `json:"disc,omitempty"`
	Keys  []int64 `json:"keys,omitempty"` // keyframe offsets (ms) from Start
}

func (s *dvrSeg) end() int64 { return s.Start + s.Dur }

type dvrRun struct {
	in     *Input
	dir    string
	cancel context.CancelFunc
	done   chan struct{}

	mu        sync.Mutex
	segs      []*dvrSeg
	nextSeq   int
	discSeq   int // discontinuities dropped from the head of the window
	bytes     int64
	recs      map[string]*recRun
	err       string
	lastAdded time.Time
	added     chan struct{}
	manual    int // manual recordings keep the ring running
}

func (d *dvrRun) file(s *dvrSeg) string {
	return filepath.Join(d.dir, s.Epoch, strconv.Itoa(s.Seq)+".ts")
}

// wantDVR reports whether the segmenter should run.
func (in *Input) wantDVRLocked() bool {
	c := in.cfg
	manual := in.dvr != nil && in.dvr.manualCount() > 0
	return !in.closed && c.Enabled && (c.DVREnabled || c.RecordEnabled || manual)
}

func (d *dvrRun) manualCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.manual
}

// applyDVR starts or stops the segmenter to match the config.
func (in *Input) applyDVR() {
	in.mu.Lock()
	want := in.wantDVRLocked()
	d := in.dvr
	in.mu.Unlock()
	switch {
	case want && d == nil:
		in.startDVR()
	case !want && d != nil:
		in.stopDVR()
	case d != nil:
		d.syncContinuous()
	}
}

func (in *Input) startDVR() {
	d := &dvrRun{in: in, dir: filepath.Join(in.e.cfg.DataDir, "dvr", in.ID), recs: map[string]*recRun{},
		added: make(chan struct{})}
	d.load()
	ctx, cancel := context.WithCancel(in.e.ctx)
	d.cancel, d.done = cancel, make(chan struct{})
	in.mu.Lock()
	if in.dvr != nil {
		in.mu.Unlock()
		cancel()
		return
	}
	in.dvr = d
	in.mu.Unlock()
	go func() {
		defer close(d.done)
		d.run(ctx)
	}()
}

func (in *Input) stopDVR() {
	in.mu.Lock()
	d := in.dvr
	in.dvr = nil
	in.mu.Unlock()
	if d == nil {
		return
	}
	d.cancel()
	<-d.done
	d.mu.Lock()
	recs := make([]*recRun, 0, len(d.recs))
	for _, r := range d.recs {
		recs = append(recs, r)
	}
	d.mu.Unlock()
	for _, r := range recs {
		d.stopRec(r.rec.ID, "input stopped")
	}
}

// load restores the index left by a previous run.
func (d *dvrRun) load() {
	f, err := os.Open(filepath.Join(d.dir, "index.jsonl"))
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var s dvrSeg
		if json.Unmarshal(sc.Bytes(), &s) != nil {
			continue
		}
		if _, err := os.Stat(d.file(&s)); err != nil {
			continue
		}
		d.segs = append(d.segs, &s)
		d.bytes += s.Bytes
		if s.Seq >= d.nextSeq {
			d.nextSeq = s.Seq + 1
		}
	}
	sort.Slice(d.segs, func(i, j int) bool { return d.segs[i].Seq < d.segs[j].Seq })
	if len(d.segs) > 0 {
		d.segs[0].Disc = false
		d.nextSeq++ // leave a gap: the next segment follows a restart
	}
}

func (d *dvrRun) run(ctx context.Context) {
	in := d.in
	in.acquire()
	defer in.release()
	go d.sweeper(ctx)
	for ctx.Err() == nil {
		prog, err := in.sw.WaitProgram(ctx, true)
		if err != nil {
			return
		}
		r := prog.AddReader(core.ReaderOptions{Name: "dvr:" + in.ID, StartMode: core.StartAtNextKey, Buffer: 4096})
		if r == nil {
			continue
		}
		epoch := strconv.FormatInt(time.Now().UnixMilli(), 36)
		if err := d.segment(ctx, r, prog.Tracks(), epoch); err != nil {
			d.mu.Lock()
			d.err = err.Error()
			d.mu.Unlock()
			in.e.log.Warn("dvr segmenter", "input", in.ID, "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
		r.Close()
	}
}

type segWriter struct {
	seg      *dvrSeg
	f        *os.File
	ts       *mux.TSOut
	firstDTS time.Duration
	lastDTS  time.Duration
	opened   time.Time
}

func (d *dvrRun) segment(ctx context.Context, r *core.Reader, tracks []*core.Track, epoch string) error {
	if err := os.MkdirAll(filepath.Join(d.dir, epoch), 0o755); err != nil {
		return err
	}
	vi := -1
	var sel []int
	for i, t := range tracks {
		if t.Kind == core.Video && vi < 0 {
			vi = i
		}
		sel = append(sel, i)
	}
	var cur *segWriter
	firstOfEpoch := true
	closeCur := func(next time.Duration) {
		if cur == nil {
			return
		}
		s := cur.seg
		dur := next - cur.firstDTS
		if next <= cur.firstDTS || dur > 30*time.Second {
			dur = cur.lastDTS - cur.firstDTS + 33*time.Millisecond
		}
		s.Dur = max(dur.Milliseconds(), 1)
		cur.f.Close()
		if st, err := os.Stat(cur.f.Name()); err == nil {
			s.Bytes = st.Size()
		}
		d.add(s)
		cur = nil
	}
	idle := time.NewTimer(3 * time.Second)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			closeCur(0)
			return nil
		case <-r.Done():
			closeCur(0)
			return nil
		case <-idle.C:
			closeCur(0) // the program stalled: close the open segment so it is usable
			idle.Reset(3 * time.Second)
			continue
		case u := <-r.C():
			idle.Reset(3 * time.Second)
			start := vi < 0 || (u.Track == vi && u.Key)
			if cur == nil && !start {
				continue
			}
			if cur != nil && start && (time.Since(cur.opened) >= segTarget || u.DTS-cur.firstDTS >= segTarget || u.Discontinuity) {
				closeCur(u.DTS)
			}
			if cur == nil {
				d.mu.Lock()
				seq := d.nextSeq
				d.nextSeq++
				d.mu.Unlock()
				s := &dvrSeg{Seq: seq, Epoch: epoch, Start: time.Now().UnixMilli(), Disc: u.Discontinuity || firstOfEpoch}
				firstOfEpoch = false
				f, err := os.Create(d.file(s))
				if err != nil {
					return err
				}
				ts, err := mux.NewTSOut(f, tracks, sel, 128*1024)
				if err != nil {
					f.Close()
					return err
				}
				cur = &segWriter{seg: s, f: f, ts: ts, firstDTS: u.DTS, opened: time.Now()}
			}
			if u.Key && u.Track == vi {
				cur.seg.Keys = append(cur.seg.Keys, (u.DTS - cur.firstDTS).Milliseconds())
			}
			if err := cur.ts.Write(u); err != nil {
				cur.f.Close()
				return err
			}
			if u.DTS > cur.lastDTS || cur.lastDTS == 0 {
				cur.lastDTS = u.DTS
			}
		}
	}
}

// add appends a finished segment to the index and hands it to active recordings.
func (d *dvrRun) add(s *dvrSeg) {
	line, _ := json.Marshal(s)
	d.mu.Lock()
	d.segs = append(d.segs, s)
	d.bytes += s.Bytes
	d.lastAdded = time.Now()
	d.err = ""
	if f, err := os.OpenFile(filepath.Join(d.dir, "index.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		f.Write(append(line, '\n'))
		f.Close()
	}
	recs := make([]*recRun, 0, len(d.recs))
	for _, r := range d.recs {
		recs = append(recs, r)
	}
	close(d.added)
	d.added = make(chan struct{})
	d.mu.Unlock()
	for _, r := range recs {
		r.addSegment(d, s)
	}
	d.syncContinuous()
}

// sweeper trims the window and ends continuous recordings when the input stops.
func (d *dvrRun) sweeper(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		cfg := d.in.Config()
		window := time.Duration(cfg.DVRWindowS) * time.Second
		if !cfg.DVREnabled {
			window = 30 * time.Second // recording only: keep a short live edge
		}
		cutoff := time.Now().Add(-window).UnixMilli()
		archive := cfg.DVREnabled && cfg.DVRArchiveStorageID != ""
		d.mu.Lock()
		var drop []*dvrSeg
		var staged []*store.DVRChunk
		if archive {
			staged, drop = d.archiveHeadLocked(cutoff, cfg)
		} else {
			n := 0
			for n < len(d.segs)-1 && d.segs[n].end() < cutoff {
				n++
			}
			drop = d.popLocked(n)
		}
		for _, s := range drop {
			os.Remove(d.file(s))
		}
		if len(drop) > 0 {
			d.rewriteIndexLocked()
		}
		idle := !d.lastAdded.IsZero() && time.Since(d.lastAdded) > 15*time.Second
		var cont *recRun
		for _, r := range d.recs {
			if r.rec.Trigger == "continuous" {
				cont = r
			}
		}
		d.mu.Unlock()
		for _, c := range staged {
			d.in.e.queueChunk(c)
		}
		if len(drop) > 0 {
			d.removeEmptyEpochs()
		}
		if idle && cont != nil {
			d.stopRec(cont.rec.ID, "") // the session ended
		}
	}
}

// popLocked removes the n oldest segments from the window (their files stay until the caller
// removes them).
func (d *dvrRun) popLocked(n int) []*dvrSeg {
	drop := append([]*dvrSeg(nil), d.segs[:n]...)
	for i := 0; i < n; i++ {
		if i+1 < len(d.segs) && d.segs[i+1].Disc {
			d.discSeq++
		}
		d.bytes -= d.segs[i].Bytes
	}
	d.segs = d.segs[n:]
	return drop
}

func (d *dvrRun) rewriteIndexLocked() {
	tmp := filepath.Join(d.dir, "index.jsonl.tmp")
	f, err := os.Create(tmp)
	if err != nil {
		return
	}
	w := bufio.NewWriter(f)
	for _, s := range d.segs {
		b, _ := json.Marshal(s)
		w.Write(append(b, '\n'))
	}
	w.Flush()
	f.Close()
	os.Rename(tmp, filepath.Join(d.dir, "index.jsonl"))
}

func (d *dvrRun) removeEmptyEpochs() {
	ents, _ := os.ReadDir(d.dir)
	for _, e := range ents {
		if e.IsDir() {
			os.Remove(filepath.Join(d.dir, e.Name())) // fails unless empty
		}
	}
}

func (in *Input) dvrStatusLocked() *DVRStatus {
	c := in.cfg
	d := in.dvr
	if !c.DVREnabled && d == nil {
		return nil
	}
	st := &DVRStatus{Enabled: c.DVREnabled, WindowS: c.DVRWindowS, Running: d != nil}
	if d == nil {
		return st
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st.Segments, st.Bytes, st.Error = len(d.segs), d.bytes, d.err
	if n := len(d.segs); n > 0 {
		st.OldestAt, st.NewestAt = d.segs[0].Start, d.segs[n-1].end()
	}
	for id := range d.recs {
		st.Recordings = append(st.Recordings, id)
	}
	return st
}

// ── clip support ────────────────────────────────────────────────────────────

// segmentsFor returns the window segments overlapping [from, to] (unix ms) and the start of the
// oldest segment in the window (0 when it is empty). It waits up to 8 s for the segment holding
// "to" to finish.
func (d *dvrRun) segmentsFor(ctx context.Context, from, to int64) ([]*dvrSeg, int64, error) {
	deadline := time.Now().Add(8 * time.Second)
	for {
		d.mu.Lock()
		var newest int64
		if n := len(d.segs); n > 0 {
			newest = d.segs[n-1].end()
		}
		ch := d.added
		d.mu.Unlock()
		if newest >= to || newest == 0 || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-ch:
		case <-time.After(time.Until(deadline)):
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []*dvrSeg
	for _, s := range d.segs {
		if s.end() > from && s.Start < to {
			out = append(out, s)
		}
	}
	var first int64
	if len(d.segs) > 0 {
		first = d.segs[0].Start
	}
	return out, first, nil
}

// ── HLS DVR playlist ────────────────────────────────────────────────────────

// DVRToken signs a token for an input's DVR playlist.
func (e *Engine) DVRToken(inputID string, ttl time.Duration) (string, time.Time) {
	return e.PlaybackToken("dvr:"+inputID, ttl)
}

// DVRArchiveToken signs a token for an input's archive playlist. It is separate from the window's
// token so a clip desk link can be given the live window without the archive.
func (e *Engine) DVRArchiveToken(inputID string, ttl time.Duration) (string, time.Time) {
	return e.PlaybackToken("dvrarchive:"+inputID, ttl)
}

// ServeDVR serves /hls/{input}/dvr.m3u8 and /hls/{input}/dvr/{seq}.ts.
func (e *Engine) ServeDVR(w http.ResponseWriter, r *http.Request, inputID, rest string) {
	token := r.URL.Query().Get("token")
	if rest == "archive.m3u8" || strings.HasPrefix(rest, "archive/") {
		if !e.CheckToken("dvrarchive:"+inputID, token) {
			http.Error(w, "missing or invalid token", http.StatusUnauthorized)
			return
		}
		e.serveArchive(w, r, inputID, rest, token)
		return
	}
	if !e.CheckToken("dvr:"+inputID, token) {
		http.Error(w, "missing or invalid token", http.StatusUnauthorized)
		return
	}
	in := e.Input(inputID)
	if in == nil {
		http.NotFound(w, r)
		return
	}
	in.mu.Lock()
	d := in.dvr
	in.mu.Unlock()
	if d == nil {
		http.Error(w, "DVR is not running for this input", http.StatusNotFound)
		return
	}
	if rest == "dvr.m3u8" {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte(d.playlist(token)))
		return
	}
	name, ok := strings.CutPrefix(rest, "dvr/")
	seqStr, ok2 := strings.CutSuffix(name, ".ts")
	seq, err := strconv.Atoi(seqStr)
	if !ok || !ok2 || err != nil {
		http.NotFound(w, r)
		return
	}
	d.mu.Lock()
	var seg *dvrSeg
	if i := sort.Search(len(d.segs), func(i int) bool { return d.segs[i].Seq >= seq }); i < len(d.segs) && d.segs[i].Seq == seq {
		seg = d.segs[i]
	}
	d.mu.Unlock()
	if seg == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "max-age=3600")
	http.ServeFile(w, r, d.file(seg))
}

func (d *dvrRun) playlist(token string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var b strings.Builder
	target := int64(2)
	for _, s := range d.segs {
		target = max(target, int64(math.Ceil(float64(s.Dur)/1000)))
	}
	q := "?token=" + token
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:%d\n", target)
	if len(d.segs) > 0 {
		fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-DISCONTINUITY-SEQUENCE:%d\n", d.segs[0].Seq, d.discSeq)
	}
	for i, s := range d.segs {
		if i > 0 && (s.Disc || s.Epoch != d.segs[i-1].Epoch || s.Seq != d.segs[i-1].Seq+1) {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n#EXTINF:%.3f,\ndvr/%d.ts%s\n",
			time.UnixMilli(s.Start).UTC().Format("2006-01-02T15:04:05.000Z"), float64(s.Dur)/1000, s.Seq, q)
	}
	return b.String()
}

// ── recordings ──────────────────────────────────────────────────────────────

type recRun struct {
	rec        *store.Recording
	dir        string
	format     string
	rotate     string
	mu         sync.Mutex
	part       int
	partStart  int64
	partBytes  int64
	linked     []string
	firstStart int64
	lastEnd    int64
	pending    sync.WaitGroup
	totalBytes int64
	failed     string
}

// syncContinuous starts or ends the continuous recording to match record_enabled.
func (d *dvrRun) syncContinuous() {
	cfg := d.in.Config()
	d.mu.Lock()
	var cont *recRun
	for _, r := range d.recs {
		if r.rec.Trigger == "continuous" {
			cont = r
		}
	}
	live := !d.lastAdded.IsZero() && time.Since(d.lastAdded) < 15*time.Second
	d.mu.Unlock()
	switch {
	case cfg.RecordEnabled && cont == nil && live:
		if _, err := d.startRec("continuous"); err != nil {
			d.in.e.log.Warn("start recording", "input", d.in.ID, "err", err)
		}
	case !cfg.RecordEnabled && cont != nil:
		d.stopRec(cont.rec.ID, "")
	}
}

func (d *dvrRun) startRec(trigger string) (*store.Recording, error) {
	cfg := d.in.Config()
	format := cfg.RecordFormat
	if format == "" {
		format = "fmp4"
	}
	rec := &store.Recording{ID: ids.New(), InputID: d.in.ID, Trigger: trigger, Status: "recording", Format: format,
		StartedAt: time.Now().UnixMilli()}
	if err := d.in.e.st.CreateRecording(context.Background(), rec); err != nil {
		return nil, err
	}
	rr := &recRun{rec: rec, dir: filepath.Join(d.in.e.cfg.DataDir, "recordings", rec.ID), format: format, rotate: cfg.RecordRotate}
	if err := os.MkdirAll(rr.dir, 0o755); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.recs[rec.ID] = rr
	if trigger != "continuous" {
		d.manual++
	}
	d.mu.Unlock()
	d.in.e.event("recording.started", events.Info, "recording", rec.ID, map[string]any{"input_id": d.in.ID, "trigger": trigger})
	return rec, nil
}

func (r *recRun) addSegment(d *dvrRun, s *dvrSeg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	dst := filepath.Join(r.dir, fmt.Sprintf("seg-%09d.ts", s.Seq))
	if err := os.Link(d.file(s), dst); err != nil {
		if err := copyFile(d.file(s), dst); err != nil {
			r.failed = err.Error()
			return
		}
	}
	if r.firstStart == 0 {
		r.firstStart = s.Start
	}
	if r.partStart == 0 {
		r.partStart = s.Start
	}
	r.linked = append(r.linked, dst)
	r.partBytes += s.Bytes
	r.lastEnd = s.end()
	cut := false
	switch r.rotate {
	case "hourly":
		cut = time.UnixMilli(s.end()).Truncate(time.Hour) != time.UnixMilli(r.partStart).Truncate(time.Hour)
	case "size":
		cut = r.partBytes >= 1<<30
	}
	if cut {
		r.cutPartLocked(d.in.e)
	}
}

// cutPartLocked finalises the linked segments into one file, in the background.
func (r *recRun) cutPartLocked(e *Engine) {
	if len(r.linked) == 0 {
		return
	}
	segs, part, start, end := r.linked, r.part, r.partStart, r.lastEnd
	r.linked, r.part, r.partStart, r.partBytes = nil, r.part+1, 0, 0
	r.pending.Add(1)
	go func() {
		defer r.pending.Done()
		ext := ".mp4"
		if r.format == "mkv" {
			ext = ".mkv"
		}
		out := filepath.Join(r.dir, fmt.Sprintf("part-%03d%s", part, ext))
		if err := e.remux(segs, out, r.format, 0, 0); err != nil {
			r.mu.Lock()
			r.failed = err.Error()
			r.mu.Unlock()
			e.log.Warn("recording finalise failed", "recording", r.rec.ID, "err", err)
			return
		}
		for _, s := range segs {
			os.Remove(s)
		}
		st, _ := os.Stat(out)
		size := int64(0)
		if st != nil {
			size = st.Size()
		}
		r.mu.Lock()
		r.totalBytes += size
		r.mu.Unlock()
		f := &store.RecordingFile{ID: ids.New(), Seq: part, LocalPath: out, StartAt: start, DurationMS: end - start, Bytes: size}
		if err := e.st.AddRecordingFile(context.Background(), r.rec.ID, f); err != nil {
			e.log.Warn("recording file", "err", err)
			return
		}
		in := e.Input(r.rec.InputID)
		if in != nil {
			if sid := in.Config().RecordStorageID; sid != "" {
				key := fmt.Sprintf("recordings/%s/%s/%s", in.Config().Slug, r.rec.ID, filepath.Base(out))
				e.queueUpload(sid, "recording_file", f.ID, out, key)
			}
		}
	}()
}

// stopRec ends a recording: the remaining segments are finalised and the row completed.
func (d *dvrRun) stopRec(id, reason string) bool {
	d.mu.Lock()
	r := d.recs[id]
	if r == nil {
		d.mu.Unlock()
		return false
	}
	delete(d.recs, id)
	if r.rec.Trigger != "continuous" && d.manual > 0 {
		d.manual--
	}
	d.mu.Unlock()
	e := d.in.e
	r.mu.Lock()
	r.cutPartLocked(e)
	r.mu.Unlock()
	rec := r.rec
	rec.Status = "finalizing"
	rec.EndedAt = time.Now().UnixMilli()
	_ = e.st.UpdateRecording(context.Background(), rec)
	go func() {
		r.pending.Wait()
		r.mu.Lock()
		rec.Bytes = r.totalBytes
		if r.firstStart > 0 {
			rec.DurationMS = r.lastEnd - r.firstStart
		}
		rec.Status, rec.Error = "complete", r.failed
		if r.failed != "" {
			rec.Status = "failed"
		}
		if rec.Bytes == 0 && r.failed == "" {
			rec.Status, rec.Error = "failed", firstNonEmpty(reason, "no media was recorded")
		}
		r.mu.Unlock()
		_ = e.st.UpdateRecording(context.Background(), rec)
		os.Remove(filepath.Join(r.dir, "list.txt"))
		typ, sev := "recording.completed", events.Info
		if rec.Status == "failed" {
			typ, sev = "recording.failed", events.Warning
		}
		e.event(typ, sev, "recording", rec.ID, map[string]any{"input_id": rec.InputID, "bytes": rec.Bytes,
			"duration_ms": rec.DurationMS, "error": rec.Error})
	}()
	if d.manualCount() == 0 {
		go d.in.applyDVR() // the ring may no longer be needed
	}
	return true
}

// StartRecording starts a manual recording of an input (the ring starts if needed).
func (in *Input) StartRecording(trigger string) (*store.Recording, error) {
	in.mu.Lock()
	if !in.cfg.Enabled {
		in.mu.Unlock()
		return nil, ErrDisabled
	}
	in.mu.Unlock()
	in.mu.Lock()
	d := in.dvr
	in.mu.Unlock()
	if d == nil {
		in.startDVR()
		in.mu.Lock()
		d = in.dvr
		in.mu.Unlock()
	}
	if d == nil {
		return nil, fmt.Errorf("could not start the DVR ring")
	}
	return d.startRec(trigger)
}

// StopRecording ends a recording running on this input.
func (in *Input) StopRecording(id string) bool {
	in.mu.Lock()
	d := in.dvr
	in.mu.Unlock()
	return d != nil && d.stopRec(id, "")
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}
