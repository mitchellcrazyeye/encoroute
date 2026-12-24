package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

// TestSpec describes a test pattern: test://<height>p<fps>[?mode=loop&tone=<hz>&label=<text>].
type TestSpec struct {
	Width, Height, FPS int
	Loop               bool
	ToneHz             int
	Label              string
}

var presetRe = regexp.MustCompile(`^(\d{3,4})p(\d{2,3})?$`)
var labelClean = regexp.MustCompile(`[^A-Za-z0-9 ._#()/-]`)

// ParseTestURL validates and parses a test source URL plus optional JSON options
// ({"tone_hz":1000,"label":"Studio A","mode":"loop"}).
func ParseTestURL(raw string, opts json.RawMessage) (TestSpec, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "test" {
		return TestSpec{}, fmt.Errorf("test source must look like test://1080p60")
	}
	m := presetRe.FindStringSubmatch(u.Host + strings.TrimPrefix(u.Path, "/"))
	if m == nil {
		return TestSpec{}, fmt.Errorf("unknown test preset %q (use e.g. 1080p60, 720p30)", u.Host)
	}
	h, _ := strconv.Atoi(m[1])
	widths := map[int]int{360: 640, 480: 854, 540: 960, 576: 1024, 720: 1280, 1080: 1920, 1440: 2560, 2160: 3840}
	w, ok := widths[h]
	if !ok {
		return TestSpec{}, fmt.Errorf("unsupported test height %d", h)
	}
	fps := 30
	if m[2] != "" {
		fps, _ = strconv.Atoi(m[2])
	}
	if fps < 1 || fps > 120 {
		return TestSpec{}, fmt.Errorf("unsupported frame rate %d", fps)
	}
	s := TestSpec{Width: w, Height: h, FPS: fps, ToneHz: 1000}
	var o struct {
		ToneHz *int   `json:"tone_hz"`
		Label  string `json:"label"`
		Mode   string `json:"mode"`
	}
	if len(opts) > 0 && string(opts) != "null" {
		if err := json.Unmarshal(opts, &o); err != nil {
			return TestSpec{}, fmt.Errorf("invalid test_options: %w", err)
		}
	}
	q := u.Query()
	if o.ToneHz != nil {
		s.ToneHz = *o.ToneHz
	}
	if v := q.Get("tone"); v != "" {
		s.ToneHz, _ = strconv.Atoi(v)
	}
	if s.ToneHz < 0 || s.ToneHz > 20000 {
		return TestSpec{}, fmt.Errorf("tone must be 0 (silence) to 20000 Hz")
	}
	s.Label = o.Label
	if v := q.Get("label"); v != "" {
		s.Label = v
	}
	s.Label = strings.TrimSpace(labelClean.ReplaceAllString(s.Label, ""))
	if len(s.Label) > 48 {
		s.Label = s.Label[:48]
	}
	s.Loop = q.Get("mode") == "loop" || o.Mode == "loop"
	return s, nil
}

func (s TestSpec) key() string {
	return fmt.Sprintf("%dx%d@%d/loop=%v/tone=%d/label=%s", s.Width, s.Height, s.FPS, s.Loop, s.ToneHz, s.Label)
}

func (s TestSpec) bitrateK() int {
	switch {
	case s.Height >= 2160:
		return 16000
	case s.Height >= 1080:
		return 6000
	case s.Height >= 720:
		return 3500
	}
	return 1500
}

// testSources shares one generator per distinct spec across all test inputs (ARCHITECTURE §3.8).
type testSources struct {
	e    *Engine
	mu   sync.Mutex
	gens map[string]*testGen
}

type testGen struct {
	spec   TestSpec
	sw     *core.Switcher
	refs   int
	cancel context.CancelFunc
	idle   *time.Timer
}

func newTestSources(e *Engine) *testSources { return &testSources{e: e, gens: map[string]*testGen{}} }

func (ts *testSources) acquire(spec TestSpec) *testGen {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	g := ts.gens[spec.key()]
	if g == nil {
		ctx, cancel := context.WithCancel(ts.e.ctx)
		g = &testGen{spec: spec, sw: core.NewSwitcher("test:" + spec.key()), cancel: cancel}
		ts.gens[spec.key()] = g
		go ts.loop(ctx, g)
	}
	if g.idle != nil {
		g.idle.Stop()
		g.idle = nil
	}
	g.refs++
	return g
}

func (ts *testSources) release(g *testGen) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	g.refs--
	if g.refs > 0 {
		return
	}
	g.idle = time.AfterFunc(5*time.Second, func() {
		ts.mu.Lock()
		defer ts.mu.Unlock()
		if g.refs == 0 && ts.gens[g.spec.key()] == g {
			delete(ts.gens, g.spec.key())
			g.cancel()
		}
	})
}

// run feeds a test input from the shared generator until ctx ends.
func (ts *testSources) run(ctx context.Context, cfg *store.Input, attach AttachFunc) error {
	spec, err := ParseTestURL(cfg.SourceURL, cfg.TestOptions)
	if err != nil {
		return err
	}
	g := ts.acquire(spec)
	defer ts.release(g)
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	prog, err := g.sw.WaitProgram(wctx, true)
	cancel()
	if err != nil {
		return fmt.Errorf("test generator did not start: %w", err)
	}
	if err := waitReady(ctx, prog, 30*time.Second); err != nil {
		return err
	}
	r := prog.AddReader(core.ReaderOptions{Name: "test:" + cfg.Slug, StartMode: core.StartFromGOP, Buffer: 2048})
	if r == nil {
		return errors.New("test generator restarted")
	}
	defer r.Close()
	src, err := attach(prog.Tracks())
	if err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.Done():
			return errors.New("test generator restarted")
		case u := <-r.C():
			src.Write(u)
		}
	}
}

func (ts *testSources) loop(ctx context.Context, g *testGen) {
	defer g.sw.Close()
	log := ts.e.log.With("test", g.spec.key())
	for ctx.Err() == nil {
		started := time.Now()
		err := ts.runFFmpeg(ctx, g)
		if ctx.Err() != nil {
			return
		}
		log.Warn("test generator stopped", "err", err)
		wait := 2 * time.Second
		if time.Since(started) < 5*time.Second {
			wait = 10 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func fontFile() string {
	for _, f := range []string{
		"/usr/share/fonts/truetype/dejavu/DejaVuSansMono-Bold.ttf",
		"/usr/share/fonts/TTF/DejaVuSansMono-Bold.ttf",
		"C:/Windows/Fonts/consolab.ttf",
	} {
		if _, err := os.Stat(f); err == nil {
			return f
		}
	}
	return ""
}

func escFilterPath(p string) string {
	return strings.NewReplacer(`\`, `/`, `:`, `\\:`, `'`, `\\'`).Replace(p)
}

// generatorArgs builds the lavfi graph: SMPTE HD bars, burned-in timecode (time of day),
// optional label and a 1 kHz tone at -18 dBFS (sine's default amplitude).
func generatorArgs(s TestSpec, duration time.Duration, out string) []string {
	font := ""
	if f := fontFile(); f != "" {
		font = "fontfile='" + escFilterPath(f) + "':"
	}
	now := time.Now()
	tc := fmt.Sprintf(`%02d\:%02d\:%02d\:00`, now.Hour(), now.Minute(), now.Second())
	if duration > 0 {
		tc = `00\:00\:00\:00`
	}
	size := s.Height / 9
	vf := fmt.Sprintf("drawtext=%stimecode='%s':rate=%d:fontsize=%d:fontcolor=white:box=1:boxcolor=black@0.65:boxborderw=%d:x=(w-tw)/2:y=h*0.70",
		font, tc, s.FPS, size, size/6)
	if s.Label != "" {
		vf += fmt.Sprintf(",drawtext=%stext='%s':fontsize=%d:fontcolor=white:box=1:boxcolor=black@0.65:boxborderw=%d:x=(w-tw)/2:y=h*0.08",
			font, strings.ReplaceAll(s.Label, ":", `\:`), size/2, size/10)
	}
	gop := 2 * s.FPS
	br := s.bitrateK()
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if duration == 0 {
		args = append(args, "-re")
	}
	args = append(args,
		"-f", "lavfi", "-i", fmt.Sprintf("smptehdbars=size=%dx%d:rate=%d", s.Width, s.Height, s.FPS))
	if s.ToneHz > 0 {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%d:sample_rate=48000", s.ToneHz))
	} else {
		args = append(args, "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo")
	}
	if duration > 0 {
		args = append(args, "-t", fmt.Sprintf("%.3f", duration.Seconds()))
	}
	args = append(args,
		"-filter_complex", "[0:v]"+vf+"[v]", "-map", "[v]", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "high", "-pix_fmt", "yuv420p",
		"-g", strconv.Itoa(gop), "-keyint_min", strconv.Itoa(gop), "-sc_threshold", "0", "-bf", "0",
		"-b:v", fmt.Sprintf("%dk", br), "-maxrate", fmt.Sprintf("%dk", br), "-bufsize", fmt.Sprintf("%dk", br),
		"-x264-params", "repeat-headers=1",
		"-c:a", "aac", "-b:a", "128k", "-ar", "48000", "-ac", "2",
		"-f", "mpegts", "-muxdelay", "0", "-muxpreload", "0", out)
	return args
}

func (ts *testSources) runFFmpeg(ctx context.Context, g *testGen) error {
	var args []string
	if g.spec.Loop {
		file, err := ts.renderLoop(ctx, g.spec)
		if err != nil {
			return err
		}
		args = []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-re", "-stream_loop", "-1", "-i", file,
			"-c", "copy", "-f", "mpegts", "-muxdelay", "0", "-muxpreload", "0", "pipe:1"}
	} else {
		args = generatorArgs(g.spec, 0, "pipe:1")
	}
	cmd := exec.CommandContext(ctx, ts.e.cfg.FFmpeg, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &tailBuffer{max: 2048}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot start ffmpeg (%s): %w", ts.e.cfg.FFmpeg, err)
	}
	var src *core.Source
	err = mux.ReadTS(bufio.NewReaderSize(stdout, 256*1024), func(tracks []*core.Track) (*core.Source, error) {
		src = g.sw.Attach("generator", tracks)
		return src, nil
	})
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if src != nil {
		src.Detach()
	}
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return fmt.Errorf("%v: %s", err, msg)
	}
	return err
}

// renderLoop encodes a 10-second clip once (at the lowest priority) and caches it, so loop
// mode costs no encoding while it plays (ARCHITECTURE §3.8).
func (ts *testSources) renderLoop(ctx context.Context, s TestSpec) (string, error) {
	dir := filepath.Join(ts.e.cfg.DataDir, "cache", "testsrc")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(s.key(), "_") + ".ts"
	file := filepath.Join(dir, name)
	if _, err := os.Stat(file); err == nil {
		return file, nil
	}
	tmp := file + ".tmp"
	args := append([]string{"-y"}, generatorArgs(s, 10*time.Second, tmp)...)
	cmd := exec.CommandContext(ctx, ts.e.cfg.FFmpeg, args...)
	out := &tailBuffer{max: 2048}
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("rendering loop clip: %v: %s", err, strings.TrimSpace(out.String()))
	}
	return file, os.Rename(tmp, file)
}

// tailBuffer keeps the last max bytes written.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

var _ io.Writer = (*tailBuffer)(nil)
