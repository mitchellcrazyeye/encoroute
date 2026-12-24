package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

// BuiltinSlateID is the id of the slate Encoroute creates on first start.
const BuiltinSlateID = "slate_builtin"

// spsFPS reads the frame rate from a video track's SPS timing info (0 if absent).
func spsFPS(t *core.Track) float64 {
	switch t.Codec {
	case core.H264:
		var s h264.SPS
		if len(t.SPS) > 0 && s.Unmarshal(t.SPS) == nil && s.VUI != nil && s.VUI.TimingInfo != nil {
			if f := s.FPS(); f > 1 && f <= 240 {
				return f
			}
		}
	case core.H265:
		var s h265.SPS
		if len(t.SPS) > 0 && s.Unmarshal(t.SPS) == nil && s.VUI != nil && s.VUI.TimingInfo != nil {
			if f := s.FPS(); f > 1 && f <= 240 {
				return f
			}
		}
	}
	return 0
}

// conformParams is what a slate must match to replace the program without re-initialising
// decoders downstream: the same track layout, codecs, resolution, frame rate and audio format.
type conformParams struct {
	Tracks []conformTrack `json:"tracks"`
}

type conformTrack struct {
	Kind     core.Kind  `json:"kind"`
	Codec    core.Codec `json:"codec"`
	Width    int        `json:"w,omitempty"`
	Height   int        `json:"h,omitempty"`
	FPS      string     `json:"fps,omitempty"`
	Profile  int        `json:"profile,omitempty"`
	Level    int        `json:"level,omitempty"`
	Rate     int        `json:"rate,omitempty"`
	Channels int        `json:"ch,omitempty"`
}

func paramsFor(tracks []*core.Track, measuredFPS float64) (conformParams, bool) {
	var p conformParams
	for _, t := range tracks {
		ct := conformTrack{Kind: t.Kind, Codec: t.Codec}
		switch t.Kind {
		case core.Video:
			ct.Width, ct.Height = t.Resolution()
			if ct.Width == 0 {
				return p, false
			}
			f := spsFPS(t)
			if f == 0 {
				f = measuredFPS
			}
			ct.FPS = fpsString(f)
			if t.Codec == core.H264 {
				var s h264.SPS
				if s.Unmarshal(t.SPS) == nil {
					ct.Profile, ct.Level = int(s.ProfileIdc), int(s.LevelIdc)
				}
			}
		case core.Audio:
			ct.Rate, ct.Channels = t.SampleRate, max(t.ChannelCount, 1)
			if t.Codec == core.Opus {
				ct.Rate = 48000
			}
		}
		p.Tracks = append(p.Tracks, ct)
	}
	return p, len(p.Tracks) > 0
}

// fpsString snaps a measured rate to a standard one.
func fpsString(f float64) string {
	std := []struct {
		v float64
		s string
	}{{23.976, "24000/1001"}, {24, "24"}, {25, "25"}, {29.97, "30000/1001"}, {30, "30"}, {50, "50"}, {59.94, "60000/1001"}, {60, "60"}}
	best, bd := "30", math.MaxFloat64
	for _, c := range std {
		if d := math.Abs(c.v - f); d < bd {
			best, bd = c.s, d
		}
	}
	return best
}

func (p conformParams) hash() string {
	b, _ := json.Marshal(p)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// slateClip is a conformed slate loaded in memory, ready to replay.
type slateClip struct {
	tracks []*core.Track
	units  []*core.Unit
	first  time.Duration
	dur    time.Duration
}

type slates struct {
	e    *Engine
	mu   sync.Mutex
	mem  map[string]*slateClip    // file → clip
	jobs map[string]chan struct{} // file → done
	errs map[string]string
}

func newSlates(e *Engine) *slates {
	return &slates{e: e, mem: map[string]*slateClip{}, jobs: map[string]chan struct{}{}, errs: map[string]string{}}
}

func (sl *slates) file(slateID string, p conformParams) string {
	return filepath.Join(sl.e.cfg.DataDir, "cache", "slates", slateID+"-"+p.hash()+".ts")
}

// ensure starts conforming slateID to p in the background unless it is cached or running.
func (sl *slates) ensure(slateID string, p conformParams) {
	f := sl.file(slateID, p)
	sl.mu.Lock()
	if _, ok := sl.mem[f]; ok {
		sl.mu.Unlock()
		return
	}
	if _, ok := sl.jobs[f]; ok {
		sl.mu.Unlock()
		return
	}
	if _, err := os.Stat(f); err == nil {
		sl.mu.Unlock()
		return
	}
	done := make(chan struct{})
	sl.jobs[f] = done
	sl.mu.Unlock()
	go func() {
		defer close(done)
		started := time.Now()
		err := sl.conform(slateID, p, f)
		sl.mu.Lock()
		delete(sl.jobs, f)
		if err != nil {
			sl.errs[f] = err.Error()
		} else {
			delete(sl.errs, f)
		}
		sl.mu.Unlock()
		if err != nil {
			sl.e.log.Warn("slate conform failed", "slate", slateID, "err", err)
		} else {
			sl.e.log.Info("slate conformed", "slate", slateID, "params", p.hash(), "took", time.Since(started).Round(time.Millisecond))
		}
	}()
}

// get returns the conformed clip, loading it from disk if needed (nil if not ready).
func (sl *slates) get(slateID string, p conformParams) (*slateClip, error) {
	f := sl.file(slateID, p)
	sl.mu.Lock()
	c := sl.mem[f]
	errMsg := sl.errs[f]
	_, running := sl.jobs[f]
	sl.mu.Unlock()
	if c != nil {
		return c, nil
	}
	if running {
		return nil, errors.New("the slate is still being prepared for this stream's format")
	}
	if _, err := os.Stat(f); err != nil {
		if errMsg != "" {
			return nil, errors.New("slate preparation failed: " + errMsg)
		}
		return nil, errors.New("the slate is not prepared for this stream's format yet")
	}
	c, err := loadClip(f)
	if err != nil {
		return nil, err
	}
	sl.mu.Lock()
	if len(sl.mem) > 32 {
		for k := range sl.mem {
			delete(sl.mem, k)
			break
		}
	}
	sl.mem[f] = c
	sl.mu.Unlock()
	return c, nil
}

// loadClip demuxes a conformed TS file into units on a zero-based timeline.
func loadClip(file string) (*slateClip, error) {
	fh, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	sw := core.NewSwitcher("slate-load")
	var r *core.Reader
	var prog *core.Stream
	sw.OnProgram = func(s *core.Stream) {
		prog = s
		r = s.AddReader(core.ReaderOptions{Name: "load", StartMode: core.StartNow, Buffer: 100000})
	}
	_ = mux.ReadTS(fh, func(t []*core.Track) (*core.Source, error) { return sw.Attach("file", t), nil })
	if r == nil {
		return nil, fmt.Errorf("slate file %s has no playable units", filepath.Base(file))
	}
	c := &slateClip{tracks: prog.Tracks()}
	for len(r.C()) > 0 {
		c.units = append(c.units, <-r.C())
	}
	sw.Close()
	if len(c.units) == 0 {
		return nil, fmt.Errorf("slate file %s is empty", filepath.Base(file))
	}
	sort.SliceStable(c.units, func(i, j int) bool { return c.units[i].DTS < c.units[j].DTS })
	c.first = c.units[0].DTS
	// Loop length: the end of the longest track, so no track ever overlaps itself.
	last := map[int]time.Duration{}
	step := map[int]time.Duration{}
	for _, u := range c.units {
		if prev, ok := last[u.Track]; ok && u.DTS > prev {
			step[u.Track] = u.DTS - prev
		}
		last[u.Track] = u.DTS
	}
	for t, d := range last {
		if end := d + step[t] - c.first; end > c.dur {
			c.dur = end
		}
	}
	if c.dur <= 0 {
		c.dur = time.Second
	}
	return c, nil
}

// play loops the clip into src in real time, rewriting timestamps; it costs no encoding.
func (c *slateClip) play(ctx context.Context, src *core.Source) {
	start := time.Now()
	t := time.NewTimer(0)
	defer t.Stop()
	for loop := time.Duration(0); ; loop++ {
		shift := loop * c.dur
		for _, u := range c.units {
			at := start.Add(shift + u.DTS - c.first)
			if d := time.Until(at); d > 0 {
				t.Reset(d)
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			} else if ctx.Err() != nil {
				return
			}
			nu := *u
			nu.PTS += shift
			nu.DTS += shift
			nu.NTP = time.Now()
			nu.Discontinuity = false
			src.Write(&nu)
		}
	}
}

// conform encodes the slate once, offline and at the lowest priority, in the given format.
func (sl *slates) conform(slateID string, p conformParams, out string) error {
	s, err := sl.e.st.GetSlate(context.Background(), slateID)
	if err != nil {
		return fmt.Errorf("slate %s: %w", slateID, err)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	var video *conformTrack
	rate := 48000
	for i := range p.Tracks {
		t := &p.Tracks[i]
		if t.Kind == core.Video && video == nil {
			video = t
		}
		if t.Kind == core.Audio && t.Codec == core.AAC && t.Rate > 0 {
			rate = t.Rate
		}
	}
	fps := "30"
	if video != nil {
		fps = video.FPS
	}
	seconds := 4.0
	if s.Kind == "video" && s.DurationMS > 0 {
		seconds = math.Min(float64(s.DurationMS)/1000, 10)
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-y"}
	if s.Kind == "image" {
		args = append(args, "-loop", "1", "-framerate", fps, "-i", s.SourcePath)
	} else {
		args = append(args, "-stream_loop", "-1", "-i", s.SourcePath)
	}
	if s.Audio == "tone" {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=1000:sample_rate=%d", rate))
	} else {
		args = append(args, "-f", "lavfi", "-i", fmt.Sprintf("anullsrc=r=%d:cl=mono", rate))
	}
	args = append(args, "-t", strconv.FormatFloat(seconds, 'f', 3, 64))
	vi, ai := 0, 0
	for _, t := range p.Tracks {
		switch t.Kind {
		case core.Video:
			vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1,fps=%s,format=yuv420p",
				t.Width, t.Height, t.Width, t.Height, t.FPS)
			gop := int(math.Max(1, math.Round(parseFPS(t.FPS))))
			args = append(args, "-map", "0:v:0", fmt.Sprintf("-filter:v:%d", vi), vf,
				fmt.Sprintf("-g:v:%d", vi), strconv.Itoa(gop), fmt.Sprintf("-bf:v:%d", vi), "0",
				fmt.Sprintf("-b:v:%d", vi), "1500k")
			if t.Codec == core.H265 {
				args = append(args, fmt.Sprintf("-c:v:%d", vi), "libx265", fmt.Sprintf("-preset:v:%d", vi), "fast",
					fmt.Sprintf("-x265-params:v:%d", vi), fmt.Sprintf("keyint=%d:min-keyint=%d:repeat-headers=1:log-level=error", gop, gop))
			} else {
				args = append(args, fmt.Sprintf("-c:v:%d", vi), "libx264", fmt.Sprintf("-preset:v:%d", vi), "fast",
					fmt.Sprintf("-x264-params:v:%d", vi), "repeat-headers=1:scenecut=0")
				if prof := map[int]string{66: "baseline", 77: "main", 100: "high"}[t.Profile]; prof != "" {
					args = append(args, fmt.Sprintf("-profile:v:%d", vi), prof)
				}
				if t.Level > 0 {
					args = append(args, fmt.Sprintf("-level:v:%d", vi), fmt.Sprintf("%.1f", float64(t.Level)/10))
				}
			}
			vi++
		case core.Audio:
			args = append(args, "-map", "1:a:0", fmt.Sprintf("-ac:a:%d", ai), strconv.Itoa(t.Channels),
				fmt.Sprintf("-ar:a:%d", ai), strconv.Itoa(t.Rate))
			if t.Codec == core.Opus {
				args = append(args, fmt.Sprintf("-c:a:%d", ai), "libopus", fmt.Sprintf("-b:a:%d", ai), "96k")
			} else {
				args = append(args, fmt.Sprintf("-c:a:%d", ai), "aac", fmt.Sprintf("-b:a:%d", ai), "128k")
			}
			if s.Audio == "tone" {
				args = append(args, fmt.Sprintf("-filter:a:%d", ai), "volume=-18dB")
			}
			ai++
		}
	}
	tmp := out + ".tmp"
	args = append(args, "-f", "mpegts", tmp)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := lowPriority(ctx, sl.e.cfg.FFmpeg, args)
	stderr := &tailBuffer{max: 2048}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	if _, err := loadClip(tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, out)
}

// lowPriority runs a background job under nice 19 where available.
func lowPriority(ctx context.Context, name string, args []string) *exec.Cmd {
	if nice, err := exec.LookPath("nice"); err == nil {
		return exec.CommandContext(ctx, nice, append([]string{"-n", "19", name}, args...)...)
	}
	return exec.CommandContext(ctx, name, args...)
}

// EnsureBuiltinSlate creates the "signal interrupted" slate image and its row on first start.
func (e *Engine) EnsureBuiltinSlate(ctx context.Context) error {
	if _, err := e.st.GetSlate(ctx, BuiltinSlateID); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	dir := filepath.Join(e.cfg.DataDir, "slates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	img := filepath.Join(dir, "builtin.png")
	font := ""
	if f := fontFile(); f != "" {
		font = "fontfile='" + escFilterPath(f) + "':"
	}
	vf := fmt.Sprintf("drawtext=%stext='SIGNAL INTERRUPTED':fontsize=110:fontcolor=white:x=(w-tw)/2:y=(h-th)/2-70,"+
		"drawtext=%stext='The programme will resume automatically':fontsize=46:fontcolor=0xA8B3C2:x=(w-tw)/2:y=(h/2)+50", font, font)
	cmd := exec.CommandContext(ctx, e.cfg.FFmpeg, "-hide_banner", "-loglevel", "error", "-y", "-f", "lavfi",
		"-i", "color=c=0x0F1A2A:s=1920x1080", "-vf", vf, "-frames:v", "1", img)
	stderr := &tailBuffer{max: 2048}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("render builtin slate: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return e.st.CreateSlate(ctx, &store.Slate{ID: BuiltinSlateID, Name: "Signal interrupted", SourcePath: img,
		Kind: "image", Audio: "silence", IsBuiltin: true})
}

// SlateConformStatus reports cached conformed renditions of a slate (for the API).
func (e *Engine) SlateConformStatus(slateID string) []string {
	m, _ := filepath.Glob(filepath.Join(e.cfg.DataDir, "cache", "slates", slateID+"-*.ts"))
	out := []string{}
	for _, f := range m {
		out = append(out, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), slateID+"-"), ".ts"))
	}
	return out
}

// DropSlateCache removes a slate's conformed renditions (after the slate is deleted).
func (e *Engine) DropSlateCache(slateID string) {
	m, _ := filepath.Glob(filepath.Join(e.cfg.DataDir, "cache", "slates", slateID+"-*.ts"))
	e.slates.mu.Lock()
	for _, f := range m {
		delete(e.slates.mem, f)
		os.Remove(f)
	}
	e.slates.mu.Unlock()
}
