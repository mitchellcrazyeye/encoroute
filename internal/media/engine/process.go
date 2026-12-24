package engine

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/events"
	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

// feed is anything outputs can read a program from: an input, or a processor derived from one.
type feed interface {
	feedKey() string
	Switcher() *core.Switcher
	acquire()
	release()
	reordered() bool // video uses B-frames
}

// Input implements feed.
func (in *Input) feedKey() string          { return "in:" + in.ID }
func (in *Input) Switcher() *core.Switcher { return in.sw }
func (in *Input) reordered() bool          { return in.Status().BFrames }

// procSpec describes one ffmpeg job. Identical specs on the same feed share one process
// (ARCHITECTURE §3.0: encode once and share).
type procSpec struct {
	Profile    *store.Profile `json:"profile,omitempty"`     // nil: video copied
	AudioMap   *AudioMap      `json:"audio_map,omitempty"`   // nil: every audio track
	AudioCodec string         `json:"audio_codec,omitempty"` // automatic audio-only conversion (opus, aac)
	Reason     string         `json:"-"`
}

func (s procSpec) key(src string) string {
	b, _ := json.Marshal(s)
	h := sha256.Sum256(append([]byte(src+"|"), b...))
	return hex.EncodeToString(h[:8])
}

// encodesVideo reports whether the spec runs a video encoder.
func (s procSpec) encodesVideo() bool {
	if s.Profile == nil {
		return false
	}
	for _, r := range s.Profile.Renditions {
		if r.VideoCodec != "copy" {
			return true
		}
	}
	return false
}

// Processor is one supervised ffmpeg turning a feed into a derived program.
type Processor struct {
	Key  string
	e    *Engine
	src  feed
	spec procSpec
	sw   *core.Switcher

	mu       sync.Mutex
	refs     int
	cancel   context.CancelFunc
	done     chan struct{}
	idle     *time.Timer
	state    string
	err      string
	since    time.Time
	restarts int
	speed    float64
	slowFrom time.Time
	overload bool
	args     []string
	users    map[string]string // output id → description, for /system/encoders
}

// ProcessorStatus is shown in GET /api/v1/system/encoders and in output plans.
type ProcessorStatus struct {
	Key         string   `json:"key"`
	Source      string   `json:"source"`
	Profile     string   `json:"profile,omitempty"`
	VideoEncode bool     `json:"video_encode"`
	Reason      string   `json:"reason"`
	State       string   `json:"state"`
	Error       string   `json:"error,omitempty"`
	Since       int64    `json:"since,omitempty"`
	Speed       float64  `json:"speed,omitempty"`
	Restarts    int      `json:"restarts"`
	Consumers   int      `json:"consumers"`
	UsedBy      []string `json:"used_by,omitempty"`
	FFmpegArgs  []string `json:"ffmpeg_args,omitempty"`
}

func (p *Processor) feedKey() string          { return "proc:" + p.Key }
func (p *Processor) Switcher() *core.Switcher { return p.sw }
func (p *Processor) reordered() bool {
	if p.spec.Profile == nil {
		return p.src.reordered()
	}
	for _, r := range p.spec.Profile.Renditions {
		if (r.VideoCodec == "copy" && p.src.reordered()) || (r.VideoCodec != "copy" && r.BFrames > 0) {
			return true
		}
	}
	return false
}

// processor returns the shared processor for (src, spec), creating it if needed.
func (e *Engine) processor(src feed, spec procSpec) *Processor {
	key := spec.key(src.feedKey())
	e.mu.Lock()
	defer e.mu.Unlock()
	if p := e.procs[key]; p != nil {
		return p
	}
	p := &Processor{Key: key, e: e, src: src, spec: spec, sw: core.NewSwitcher("proc-" + key), state: "idle",
		users: map[string]string{}}
	e.procs[key] = p
	return p
}

// Processors lists running and idle processors.
func (e *Engine) Processors() []ProcessorStatus {
	e.mu.Lock()
	ps := make([]*Processor, 0, len(e.procs))
	for _, p := range e.procs {
		ps = append(ps, p)
	}
	e.mu.Unlock()
	out := []ProcessorStatus{}
	for _, p := range ps {
		out = append(out, p.Status())
	}
	return out
}

// Status reports the processor's state.
func (p *Processor) Status() ProcessorStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := ProcessorStatus{Key: p.Key, Source: p.src.feedKey(), VideoEncode: p.spec.encodesVideo(), Reason: p.spec.Reason,
		State: p.state, Error: p.err, Speed: math.Round(p.speed*100) / 100, Restarts: p.restarts, Consumers: p.refs,
		FFmpegArgs: p.args}
	if p.spec.Profile != nil {
		st.Profile = p.spec.Profile.Name
	}
	if !p.since.IsZero() {
		st.Since = p.since.UnixMilli()
	}
	for _, u := range p.users {
		st.UsedBy = append(st.UsedBy, u)
	}
	return st
}

func (p *Processor) use(id, what string) {
	p.mu.Lock()
	p.users[id] = what
	p.mu.Unlock()
}

func (p *Processor) unuse(id string) {
	p.mu.Lock()
	delete(p.users, id)
	p.mu.Unlock()
}

func (p *Processor) acquire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refs++
	if p.idle != nil {
		p.idle.Stop()
		p.idle = nil
	}
	if p.cancel == nil {
		ctx, cancel := context.WithCancel(p.e.ctx)
		p.cancel, p.done = cancel, make(chan struct{})
		done := p.done
		go func() {
			defer close(done)
			p.run(ctx)
		}()
	}
}

// release drops a consumer; with none left the process stops after a short grace period, so an
// output reconnecting does not restart the encoder.
func (p *Processor) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refs > 0 {
		p.refs--
	}
	if p.refs > 0 || p.cancel == nil {
		return
	}
	if p.idle != nil {
		p.idle.Stop()
	}
	p.idle = time.AfterFunc(5*time.Second, func() {
		p.mu.Lock()
		if p.refs > 0 || p.cancel == nil {
			p.mu.Unlock()
			return
		}
		cancel, done := p.cancel, p.done
		p.cancel, p.done, p.idle = nil, nil, nil
		p.mu.Unlock()
		cancel()
		<-done
		p.e.mu.Lock()
		if p.e.procs[p.Key] == p {
			p.mu.Lock()
			if p.refs == 0 {
				delete(p.e.procs, p.Key)
			}
			p.mu.Unlock()
		}
		p.e.mu.Unlock()
	})
}

func (p *Processor) setState(state, err string) {
	p.mu.Lock()
	if p.state != state {
		p.since = time.Now()
	}
	p.state, p.err = state, err
	p.mu.Unlock()
}

func (p *Processor) run(ctx context.Context) {
	p.src.acquire()
	defer p.src.release()
	defer p.sw.Close()
	defer p.setState("idle", "")
	backoff := time.Second
	for ctx.Err() == nil {
		p.setState("waiting", "")
		prog, err := p.src.Switcher().WaitProgram(ctx, true)
		if err != nil {
			return
		}
		if err := waitReady(ctx, prog, 15*time.Second); err != nil {
			continue
		}
		tracks := prog.Tracks()
		args, err := p.e.ffmpegArgs(p.spec, tracks, p.e.statsFPS(prog))
		if err != nil {
			p.setState("error", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-prog.Done():
			case <-p.src.Switcher().Changed():
			}
			continue
		}
		p.mu.Lock()
		p.args = args
		p.mu.Unlock()
		if p.spec.encodesVideo() {
			p.e.log.Info("video encode starting", "processor", p.Key, "profile", p.spec.Profile.Name, "reason", p.spec.Reason)
		}
		started := time.Now()
		err = p.runOnce(ctx, prog, tracks, args)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, mux.ErrStreamEnded) {
			continue // the source changed layout: restart at once with the new tracks
		}
		p.mu.Lock()
		p.restarts++
		p.mu.Unlock()
		p.setState("retrying", fmt.Sprint(err))
		p.e.log.Warn("ffmpeg processor failed", "processor", p.Key, "err", err, "retry_in", backoff)
		p.e.event("transcoder.failed", events.Warning, "processor", p.Key, map[string]any{
			"reason": p.spec.Reason, "error": fmt.Sprint(err)})
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (p *Processor) runOnce(ctx context.Context, prog *core.Stream, tracks []*core.Track, args []string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.e.cfg.FFmpeg, args...)
	cmd.WaitDelay = 3 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{pw} // fd 3: -progress
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return fmt.Errorf("start ffmpeg: %w", err)
	}
	pw.Close()
	p.setState("running", "")

	// Feed: program → MPEG-TS → ffmpeg stdin.
	r := prog.AddReader(core.ReaderOptions{Name: "proc:" + p.Key, StartMode: core.StartFromGOP, Buffer: 4096})
	if r == nil {
		cancel()
		_ = cmd.Wait()
		pr.Close()
		return mux.ErrStreamEnded
	}
	feedErr := make(chan error, 1)
	go func() {
		defer stdin.Close()
		defer r.Close()
		all := make([]int, len(tracks))
		for i := range all {
			all[i] = i
		}
		ts, err := mux.NewTSOut(stdin, tracks, all, 64*1024)
		if err != nil {
			feedErr <- err
			return
		}
		feedErr <- mux.Pump(ctx, r, ts.Write)
	}()
	go p.watchProgress(ctx, pr, prog)

	// Read: ffmpeg stdout → derived program.
	readErr := mux.ReadTS(stdout, func(t []*core.Track) (*core.Source, error) {
		return p.sw.Attach("ffmpeg", t), nil
	})
	var fe error
	select {
	case fe = <-feedErr:
	default:
	}
	cancel()
	werr := cmd.Wait()
	pr.Close()
	if fe == nil {
		select {
		case fe = <-feedErr:
		case <-time.After(time.Second):
		}
	}
	if errors.Is(fe, mux.ErrStreamEnded) {
		return mux.ErrStreamEnded
	}
	msg := strings.TrimSpace(stderr.String())
	if msg != "" {
		if i := strings.LastIndex(msg, "\n"); i >= 0 && len(msg)-i < 300 {
			msg = msg[i+1:]
		}
		return fmt.Errorf("ffmpeg: %s", msg)
	}
	if werr != nil {
		return fmt.Errorf("ffmpeg: %w", werr)
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return readErr
	}
	return errors.New("ffmpeg exited")
}

// watchProgress reads ffmpeg's -progress output and raises transcoder.overload when the encode
// runs slower than real time for 10 s while the source is flowing.
func (p *Processor) watchProgress(ctx context.Context, r io.Reader, prog *core.Stream) {
	sc := bufio.NewScanner(r)
	var lastOut int64
	var lastWall time.Time
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok || k != "out_time_us" {
			continue
		}
		us, err := strconv.ParseInt(v, 10, 64)
		if err != nil || us <= 0 {
			continue
		}
		now := time.Now()
		if !lastWall.IsZero() && now.Sub(lastWall) >= 900*time.Millisecond {
			speed := float64(us-lastOut) / float64(now.Sub(lastWall).Microseconds())
			flowing := false
			for _, c := range prog.Stats.Snapshot() {
				flowing = flowing || time.Since(c.LastUnit) < time.Second
			}
			p.mu.Lock()
			p.speed = speed
			raise := false
			switch {
			case speed < 0.97 && flowing:
				if p.slowFrom.IsZero() {
					p.slowFrom = now
				}
				if !p.overload && now.Sub(p.slowFrom) >= 10*time.Second {
					p.overload, raise = true, true
				}
			default:
				p.slowFrom = time.Time{}
				p.overload = false
			}
			p.mu.Unlock()
			if raise {
				p.e.event("transcoder.overload", events.Critical, "processor", p.Key, map[string]any{
					"reason": p.spec.Reason, "speed": math.Round(speed*100) / 100})
			}
			lastOut, lastWall = us, now
		} else if lastWall.IsZero() {
			lastOut, lastWall = us, now
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// statsFPS estimates the program's frame rate from its stats (0 if unknown).
func (e *Engine) statsFPS(prog *core.Stream) float64 {
	vi := prog.VideoTrack()
	if vi < 0 {
		return 0
	}
	t := prog.Tracks()[vi]
	if f := spsFPS(t); f > 0 {
		return f
	}
	c := prog.Stats.Snapshot()[vi]
	if age := time.Since(prog.Stats.Created).Seconds(); age > 1 {
		return float64(c.Units) / age
	}
	return 0
}

// ffmpegArgs builds the command line for a spec on the given source tracks.
func (e *Engine) ffmpegArgs(s procSpec, tracks []*core.Track, srcFPS float64) ([]string, error) {
	caps := e.Capabilities()
	if caps.Error != "" {
		return nil, errors.New(caps.Error)
	}
	nv := 0
	for _, t := range tracks {
		if t.Kind == core.Video {
			nv++
		}
	}
	aud := audioTracks(tracks)
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-nostats", "-progress", "pipe:3"}

	// Hardware setup (only what the chosen encoders need).
	type venc struct {
		r        *store.Rendition
		enc, fam string
	}
	var vencs []venc
	hwInit := ""
	if s.Profile != nil {
		for _, r := range s.Profile.Renditions {
			if r.VideoCodec == "copy" {
				vencs = append(vencs, venc{r: r})
				continue
			}
			enc, fam := caps.pickVideoEncoder(r.VideoCodec, s.Profile.HWAccel)
			if enc == "" || (!caps.Encoders[enc] && fam == "") {
				return nil, fmt.Errorf("no %s encoder available in this ffmpeg build", r.VideoCodec)
			}
			if s.Profile.HWAccel != "auto" && s.Profile.HWAccel != "none" && s.Profile.HWAccel != "" && fam == "" {
				return nil, fmt.Errorf("profile asks for %s, but no working %s %s encoder was found (see /system/capabilities)",
					s.Profile.HWAccel, s.Profile.HWAccel, r.VideoCodec)
			}
			if fam == "vaapi" || fam == "qsv" {
				hwInit = fam
			}
			vencs = append(vencs, venc{r: r, enc: enc, fam: fam})
		}
	}
	switch hwInit {
	case "vaapi":
		args = append(args, "-vaapi_device", "/dev/dri/renderD128")
	case "qsv":
		args = append(args, "-init_hw_device", "qsv=hw", "-filter_hw_device", "hw")
	}
	args = append(args, "-probesize", "2000000", "-analyzeduration", "1000000", "-f", "mpegts", "-i", "pipe:0")

	var graph []string
	var maps []string
	vi := 0 // output video stream index

	// ── video ──
	if s.Profile == nil {
		if nv > 0 {
			maps = append(maps, "-map", "0:v", "-c:v", "copy")
		}
	} else if nv == 0 {
		// audio-only source: nothing to do for video renditions
	} else {
		var encoded []venc
		for _, v := range vencs {
			if v.enc != "" {
				encoded = append(encoded, v)
			}
		}
		if len(encoded) > 1 {
			labels := ""
			for k := range encoded {
				labels += fmt.Sprintf("[s%d]", k)
			}
			graph = append(graph, fmt.Sprintf("[0:v:0]split=%d%s", len(encoded), labels))
		}
		ek := 0
		for _, v := range vencs {
			if v.enc == "" {
				maps = append(maps, "-map", "0:v:0", fmt.Sprintf("-c:v:%d", vi), "copy")
				vi++
				continue
			}
			in := "[0:v:0]"
			if len(encoded) > 1 {
				in = fmt.Sprintf("[s%d]", ek)
			}
			graph = append(graph, in+videoChain(v.r, v.fam)+fmt.Sprintf("[v%d]", ek))
			maps = append(maps, "-map", fmt.Sprintf("[v%d]", ek))
			fps := srcFPS
			if f := parseFPS(v.r.FPS); f > 0 {
				fps = f
			}
			maps = append(maps, videoEncoderArgs(vi, v.r, v.enc, v.fam, fps, s.Profile.Extra)...)
			vi++
			ek++
		}
	}

	// ── audio ──
	ai := 0
	encodeAudio := func(codec string, bitrate, rate int) []string {
		var a []string
		switch codec {
		case "", "copy":
			return []string{fmt.Sprintf("-c:a:%d", ai), "copy"}
		case "aac":
			a = []string{fmt.Sprintf("-c:a:%d", ai), "aac"}
			if bitrate == 0 {
				bitrate = 160000
			}
		case "opus":
			a = []string{fmt.Sprintf("-c:a:%d", ai), "libopus"}
			rate = 48000
			if bitrate == 0 {
				bitrate = 128000
			}
		case "mp3":
			a = []string{fmt.Sprintf("-c:a:%d", ai), "libmp3lame"}
		case "ac3":
			a = []string{fmt.Sprintf("-c:a:%d", ai), "ac3"}
		}
		if bitrate > 0 {
			a = append(a, fmt.Sprintf("-b:a:%d", ai), strconv.Itoa(bitrate))
		}
		if rate > 0 {
			a = append(a, fmt.Sprintf("-ar:a:%d", ai), strconv.Itoa(rate))
		}
		return a
	}
	profCodec, profBitrate, profRate, loud := "", 0, 0, false
	if s.Profile != nil {
		profCodec, profBitrate, profRate, loud = s.Profile.AudioCodec, s.Profile.AudioBitrate, s.Profile.AudioRate, s.Profile.Loudnorm
	}
	if s.AudioCodec != "" {
		profCodec = s.AudioCodec
	}
	if s.AudioMap != nil {
		if err := s.AudioMap.check(tracks); err != nil {
			return nil, err
		}
		chains := s.AudioMap.filters(tracks, loud)
		graph = append(graph, chains...)
		for j, mt := range s.AudioMap.Tracks {
			codec := mt.Codec
			if codec == "" || codec == "copy" {
				codec = profCodec
			}
			if codec == "" || codec == "copy" {
				// A filtered track must be encoded: keep the source codec.
				codec = string(tracks[aud[mt.Channels[0].SrcTrack]].Codec)
			}
			br, rate := mt.Bitrate, mt.SampleRate
			if br == 0 {
				br = profBitrate
			}
			if rate == 0 {
				rate = profRate
			}
			maps = append(maps, "-map", fmt.Sprintf("[a%d]", j))
			maps = append(maps, encodeAudio(codec, br, rate)...)
			if mt.Name != "" {
				maps = append(maps, fmt.Sprintf("-metadata:s:a:%d", ai), "title="+mt.Name)
			}
			ai++
		}
	} else {
		for k := range aud {
			maps = append(maps, "-map", fmt.Sprintf("0:a:%d", k))
			codec := profCodec
			if codec == "copy" || codec == "" {
				if loud || profRate > 0 {
					codec = string(tracks[aud[k]].Codec) // filtering needs an encode
				}
			}
			maps = append(maps, encodeAudio(codec, profBitrate, profRate)...)
			if loud && codec != "" && codec != "copy" {
				maps = append(maps, fmt.Sprintf("-filter:a:%d", ai), "loudnorm=I=-23:LRA=7:TP=-2")
			}
			ai++
		}
	}
	if len(graph) > 0 {
		args = append(args, "-filter_complex", strings.Join(graph, ";"))
	}
	args = append(args, maps...)
	args = append(args, "-f", "mpegts", "-muxdelay", "0", "-muxpreload", "0", "-flush_packets", "1", "pipe:1")
	return args, nil
}

// videoChain is the filter chain for one encoded rendition (scale, frame rate, pixel format, upload).
func videoChain(r *store.Rendition, fam string) string {
	var f []string
	w, h := r.Width, r.Height
	switch {
	case w > 0 && h > 0:
		switch r.ScaleMode {
		case "fill":
			f = append(f, fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase", w, h), fmt.Sprintf("crop=%d:%d", w, h))
		case "stretch":
			f = append(f, fmt.Sprintf("scale=%d:%d", w, h))
		default: // fit
			f = append(f, fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2", w, h),
				fmt.Sprintf("pad=%d:%d:(ow-iw)/2:(oh-ih)/2", w, h))
		}
		f = append(f, "setsar=1")
	case w > 0:
		f = append(f, fmt.Sprintf("scale=%d:-2", w))
	case h > 0:
		f = append(f, fmt.Sprintf("scale=-2:%d", h))
	}
	if r.FPS != "" {
		if r.FPSMode == "interpolate" {
			f = append(f, "minterpolate=fps="+r.FPS)
		} else {
			f = append(f, "fps="+r.FPS)
		}
	}
	switch fam {
	case "vaapi":
		f = append(f, "format=nv12", "hwupload")
	case "qsv":
		f = append(f, "format=nv12", "hwupload=extra_hw_frames=64")
	default:
		f = append(f, "format=yuv420p")
	}
	return strings.Join(f, ",")
}

// videoEncoderArgs sets the encoder, rate control and GOP for output video stream k.
func videoEncoderArgs(k int, r *store.Rendition, enc, fam string, fps float64, extra json.RawMessage) []string {
	sp := func(opt string) string { return fmt.Sprintf("-%s:v:%d", opt, k) }
	a := []string{sp("c"), enc}
	gop := r.GOPSeconds
	if gop <= 0 {
		gop = 2
	}
	if fps <= 0 {
		fps = 30
	}
	a = append(a, sp("g"), strconv.Itoa(max(1, int(math.Round(gop*fps)))),
		sp("force_key_frames"), fmt.Sprintf("expr:gte(t,n_forced*%g)", gop), sp("bf"), strconv.Itoa(r.BFrames))
	var ex struct {
		CRF int `json:"crf"`
	}
	_ = json.Unmarshal(extra, &ex)
	switch fam {
	case "":
		preset := r.Preset
		if preset == "" {
			preset = "veryfast"
		}
		a = append(a, sp("preset"), preset)
		if enc == "libx264" || enc == "libx265" {
			a = append(a, sp("sc_threshold"), "0")
		}
		if enc == "libx264" && r.BFrames == 0 {
			a = append(a, sp("tune"), "zerolatency")
		}
	case "nvenc":
		preset := r.Preset
		if preset == "" {
			preset = "p4"
		}
		a = append(a, sp("preset"), preset, sp("tune"), "ll")
	}
	if r.H264Profile != "" && (strings.HasPrefix(enc, "h264") || enc == "libx264") {
		a = append(a, sp("profile"), r.H264Profile)
	}
	switch r.RateControl {
	case "crf":
		crf := ex.CRF
		if crf == 0 {
			crf = 23
		}
		if fam == "nvenc" {
			a = append(a, sp("rc"), "vbr", sp("cq"), strconv.Itoa(crf))
		} else {
			a = append(a, sp("crf"), strconv.Itoa(crf))
		}
	case "vbr":
		br := max(r.Bitrate, 500_000)
		mx := max(r.MaxBitrate, br)
		a = append(a, sp("b"), strconv.Itoa(br), sp("maxrate"), strconv.Itoa(mx), sp("bufsize"), strconv.Itoa(2*mx))
	default: // cbr
		br := max(r.Bitrate, 500_000)
		a = append(a, sp("b"), strconv.Itoa(br), sp("maxrate"), strconv.Itoa(br), sp("bufsize"), strconv.Itoa(2*br))
		if fam == "nvenc" {
			a = append(a, sp("rc"), "cbr")
		}
	}
	if enc == "libx264" {
		a = append(a, sp("x264-params"), "repeat-headers=1")
	}
	return a
}

func parseFPS(s string) float64 {
	if s == "" {
		return 0
	}
	if n, d, ok := strings.Cut(s, "/"); ok {
		a, e1 := strconv.ParseFloat(n, 64)
		b, e2 := strconv.ParseFloat(d, 64)
		if e1 != nil || e2 != nil || b == 0 {
			return 0
		}
		return a / b
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}
