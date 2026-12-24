package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/media/core"
)

// mixFeed is a route's feed when it takes audio from another input (ARCHITECTURE §3.6b): the
// video (and, in "add" mode, the audio) of the route's own input with the audio tracks of a
// second input. Nothing is decoded or encoded: units are re-timed onto the video's timeline.
// The video is the clock; the other input's audio is placed by arrival time, and gaps (between
// files, or while that input is down) are filled with a pre-encoded silent AAC frame so the
// audio track never stalls.
type mixFeed struct {
	e     *Engine
	key   string
	video *Input
	audio *Input
	mode  string // replace | add
	sw    *core.Switcher

	mu     sync.Mutex
	refs   int
	cancel context.CancelFunc
	done   chan struct{}
	idle   *time.Timer
	state  string
}

func (m *mixFeed) feedKey() string          { return m.key }
func (m *mixFeed) Switcher() *core.Switcher { return m.sw }
func (m *mixFeed) reordered() bool          { return m.video.reordered() }

// mixFor returns the shared mix of video's picture with audio's sound.
func (e *Engine) mixFor(video, audio *Input, mode string) *mixFeed {
	key := "mix:" + video.ID + "+" + audio.ID + "/" + mode
	e.mu.Lock()
	defer e.mu.Unlock()
	if m := e.mixes[key]; m != nil {
		return m
	}
	m := &mixFeed{e: e, key: key, video: video, audio: audio, mode: mode, sw: core.NewSwitcher(key), state: "idle"}
	e.mixes[key] = m
	return m
}

func (m *mixFeed) acquire() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refs++
	if m.idle != nil {
		m.idle.Stop()
		m.idle = nil
	}
	if m.cancel == nil {
		ctx, cancel := context.WithCancel(m.e.ctx)
		m.cancel, m.done = cancel, make(chan struct{})
		done := m.done
		go func() {
			defer close(done)
			m.run(ctx)
		}()
	}
}

func (m *mixFeed) release() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs > 0 {
		m.refs--
	}
	if m.refs > 0 || m.cancel == nil {
		return
	}
	if m.idle != nil {
		m.idle.Stop()
	}
	m.idle = time.AfterFunc(5*time.Second, func() {
		m.mu.Lock()
		if m.refs > 0 || m.cancel == nil {
			m.mu.Unlock()
			return
		}
		cancel, done := m.cancel, m.done
		m.cancel, m.done, m.idle = nil, nil, nil
		m.mu.Unlock()
		cancel()
		<-done
		m.e.mu.Lock()
		m.mu.Lock()
		if m.refs == 0 && m.e.mixes[m.key] == m {
			delete(m.e.mixes, m.key)
		}
		m.mu.Unlock()
		m.e.mu.Unlock()
	})
}

func (m *mixFeed) run(ctx context.Context) {
	m.video.acquire()
	defer m.video.release()
	m.audio.acquire() // a file input starts playing now
	defer m.audio.release()
	defer m.sw.Close()
	for ctx.Err() == nil {
		err := m.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.e.log.Debug("audio mix restarting", "mix", m.key, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// mixAudioWait is how long the mix waits for the audio input before starting without it.
const mixAudioWait = 8 * time.Second

func (m *mixFeed) runOnce(ctx context.Context) error {
	progV, err := m.video.sw.WaitProgram(ctx, true)
	if err != nil {
		return err
	}
	if err := waitReady(ctx, progV, 15*time.Second); err != nil {
		return err
	}
	actx, cancel := context.WithTimeout(ctx, mixAudioWait)
	progA, _ := m.audio.sw.WaitProgram(actx, true)
	cancel()
	if progA != nil {
		if err := waitReady(ctx, progA, 5*time.Second); err != nil {
			progA = nil
		}
	}

	// Output layout: the picture, the route input's own audio in "add" mode (or while the other
	// input has nothing to offer), then the other input's audio tracks.
	vTracks := progV.Tracks()
	var out []*core.Track
	vMap := map[int]int{}
	for i, t := range vTracks {
		if t.Kind == core.Video || m.mode == "add" || progA == nil {
			vMap[i] = len(out)
			out = append(out, t)
		}
	}
	aMap := map[int]int{}
	if progA != nil {
		for i, t := range progA.Tracks() {
			if t.Kind == core.Audio {
				aMap[i] = len(out)
				out = append(out, t)
			}
		}
	}
	if len(out) == 0 {
		return errors.New("nothing to send")
	}
	src := m.sw.Attach("mix", out)
	defer src.Detach()

	rv := progV.AddReader(core.ReaderOptions{Name: "mix-video:" + m.key, StartMode: core.StartFromGOP, Buffer: 4096})
	if rv == nil {
		return errors.New("video input restarted")
	}
	defer rv.Close()
	var raC <-chan *core.Unit
	var raDone <-chan struct{}
	if progA != nil {
		ra := progA.AddReader(core.ReaderOptions{Name: "mix-audio:" + m.key, StartMode: core.StartNow, Buffer: 4096})
		if ra == nil {
			return errors.New("audio input restarted")
		}
		defer ra.Close()
		raC, raDone = ra.C(), ra.Done()
	}
	var recheck <-chan time.Time
	if progA == nil {
		t := time.NewTicker(5 * time.Second) // start over (with the other audio) once it comes up
		defer t.Stop()
		recheck = t.C
	}

	// Silence for each of the other input's audio tracks, when it is AAC.
	type aState struct {
		out      int
		anchored bool
		offset   time.Duration // added to the audio input's DTS
		last     time.Duration // last output DTS
		have     bool
		frameDur time.Duration
		silence  []byte
		lastIn   time.Time
	}
	as := map[int]*aState{}
	for i, o := range aMap {
		t := progA.Tracks()[i]
		st := &aState{out: o}
		if t.Codec == core.AAC && t.SampleRate > 0 {
			st.frameDur = time.Duration(1024) * time.Second / time.Duration(t.SampleRate)
			if b, err := m.e.silentAAC(ctx, t.SampleRate, t.ChannelCount); err == nil {
				st.silence = b
			} else {
				m.e.log.Debug("silent AAC frame", "err", err)
			}
		}
		as[i] = st
	}

	var lastV time.Duration
	var lastVAt time.Time
	haveV := false
	vNow := func(now time.Time) time.Duration { return lastV + now.Sub(lastVAt) }
	writeSilence := func(st *aState, until time.Duration) {
		if st.silence == nil || st.frameDur == 0 || !st.have {
			return
		}
		for n := 0; st.last+st.frameDur <= until && n < 500; n++ {
			st.last += st.frameDur
			src.Write(&core.Unit{Track: st.out, PTS: st.last, DTS: st.last, NTP: time.Now(), Key: true,
				Data: [][]byte{st.silence}})
		}
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	m.mu.Lock()
	m.state = "running"
	m.mu.Unlock()
	cur := append([]*core.Track(nil), vTracks...)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-rv.Done():
			return errors.New("video input changed")
		case <-raDone:
			return errors.New("audio input changed")
		case <-recheck:
			if p, live := m.audio.sw.Program(); p != nil && live {
				return errors.New("audio input is up")
			}
		case u := <-rv.C():
			o, ok := vMap[u.Track]
			if !ok {
				continue
			}
			if t := progV.Tracks()[u.Track]; t != cur[u.Track] && t.Kind == core.Video {
				cur[u.Track] = t
				src.UpdateTrack(o, t)
			}
			if vTracks[u.Track].Kind == core.Video {
				lastV, lastVAt, haveV = u.DTS, time.Now(), true
			}
			out := *u
			out.Track = o
			src.Write(&out)
		case u := <-raC:
			st := as[u.Track]
			if st == nil || !haveV {
				continue
			}
			now := time.Now()
			target := vNow(now)
			st.lastIn = now
			if pos := u.DTS + st.offset; !st.anchored || pos-target > 800*time.Millisecond || target-pos > 800*time.Millisecond {
				st.offset, st.anchored = target-u.DTS, true
				if st.have && target > st.last+st.frameDur {
					writeSilence(st, target-st.frameDur)
				}
			}
			pos := u.DTS + st.offset
			if st.have && pos <= st.last {
				continue // never run backwards: drop until the audio catches up
			}
			st.last, st.have = pos, true
			out := *u
			out.Track, out.PTS, out.DTS = st.out, pos, pos
			out.Discontinuity = false
			src.Write(&out)
		case now := <-tick.C:
			if !haveV {
				continue
			}
			for _, st := range as { // the other input went quiet: keep the track alive
				if st.have && now.Sub(st.lastIn) > 400*time.Millisecond {
					writeSilence(st, vNow(now)-150*time.Millisecond)
				}
			}
		}
	}
}

var silentFrames sync.Map // "rate/channels" → []byte

// silentAAC returns one raw AAC-LC frame of silence for the given format, encoded once with
// ffmpeg and cached (a few bytes; audio silence, never video).
func (e *Engine) silentAAC(ctx context.Context, rate, channels int) ([]byte, error) {
	key := fmt.Sprintf("%d/%d", rate, channels)
	if v, ok := silentFrames.Load(key); ok {
		return v.([]byte), nil
	}
	if channels <= 0 {
		channels = 2
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, e.cfg.FFmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", fmt.Sprintf("anullsrc=r=%d:cl=%s", rate, map[bool]string{true: "mono", false: "stereo"}[channels == 1]),
		"-t", "0.5", "-ac", fmt.Sprint(channels), "-c:a", "aac", "-b:a", "64k", "-f", "adts", "pipe:1")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	frames := splitADTS(out)
	if len(frames) < 4 {
		return nil, errors.New("no silent frame produced")
	}
	f := bytes.Clone(frames[len(frames)/2]) // past the encoder's priming frames
	silentFrames.Store(key, f)
	return f, nil
}

// splitADTS returns the raw AAC payloads of an ADTS stream.
func splitADTS(b []byte) [][]byte {
	var out [][]byte
	for len(b) >= 7 && b[0] == 0xFF && b[1]&0xF0 == 0xF0 {
		hdr := 7
		if b[1]&0x01 == 0 {
			hdr = 9
		}
		n := int(b[3]&0x03)<<11 | int(b[4])<<3 | int(b[5]>>5)
		if n < hdr || n > len(b) {
			break
		}
		out = append(out, b[hdr:n])
		b = b[n:]
	}
	return out
}
