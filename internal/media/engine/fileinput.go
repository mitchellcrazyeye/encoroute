package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/media/core"
	"signalmedia.live/encoroute/internal/media/mux"
	"signalmedia.live/encoroute/internal/store"
)

// File inputs play prepared files from the media library in real time. ffmpeg only copies
// (-c copy into MPEG-TS), so playing costs no encoding whatever the files are.

// PlayStatus is what a file input is playing.
type PlayStatus struct {
	State      string `json:"state"` // playing | finished | waiting | stopped
	Index      int    `json:"index"` // position in the play order
	Count      int    `json:"count"`
	MediaID    string `json:"media_id,omitempty"`
	Name       string `json:"name,omitempty"`
	PositionMS int64  `json:"position_ms"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

type player struct {
	mu      sync.Mutex
	order   []string // media ids in play order (shuffled when asked)
	index   int
	posMS   int64 // resume point within order[index]
	cur     *store.MediaItem
	started time.Time // wall-clock time position 0 of the current item played
	state   string
	err     string
	kick    chan string
}

func (e *Engine) player(inputID string) *player {
	e.playMu.Lock()
	defer e.playMu.Unlock()
	p := e.players[inputID]
	if p == nil {
		p = &player{state: "stopped", kick: make(chan string, 1)}
		e.players[inputID] = p
	}
	return p
}

// PlayStatus reports a file input's playback (nil for other inputs).
func (e *Engine) PlayStatus(inputID string) *PlayStatus {
	e.playMu.Lock()
	p := e.players[inputID]
	e.playMu.Unlock()
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st := &PlayStatus{State: p.state, Index: p.index, Count: len(p.order), Error: p.err}
	if p.cur != nil {
		st.MediaID, st.Name, st.DurationMS = p.cur.ID, p.cur.Name, p.cur.DurationMS
		if p.state == "playing" {
			st.PositionMS = min(p.cur.DurationMS, time.Since(p.started).Milliseconds())
		} else {
			st.PositionMS = p.posMS
		}
	}
	return st
}

// MediaControl skips to the next file ("next") or starts the playlist over ("restart").
func (e *Engine) MediaControl(inputID, cmd string) error {
	if cmd != "next" && cmd != "restart" {
		return fmt.Errorf("unknown command %q", cmd)
	}
	p := e.player(inputID)
	p.mu.Lock()
	playing := p.state == "playing" || p.state == "finished"
	if !playing && cmd == "restart" {
		p.index, p.posMS = 0, 0
	}
	p.mu.Unlock()
	if playing {
		select {
		case p.kick <- cmd:
		default:
		}
	}
	return nil
}

func (p *player) set(state, err string) {
	p.mu.Lock()
	p.state, p.err = state, err
	p.mu.Unlock()
}

// playFiles runs a file input's playlist until ctx ends (or the playlist ends with at_end=stop).
func (e *Engine) playFiles(ctx context.Context, in *Input, cfg *store.Input, attach AttachFunc) error {
	opts, err := ParseMediaOptions(cfg.MediaOptions)
	if err != nil {
		return err
	}
	p := e.player(in.ID)
	defer func() {
		p.mu.Lock()
		if p.state == "playing" && p.cur != nil {
			p.posMS = min(p.cur.DurationMS, time.Since(p.started).Milliseconds())
		}
		if p.state != "finished" {
			p.state = "stopped"
		}
		p.mu.Unlock()
	}()
	select { // a command sent while stopped is already applied
	case <-p.kick:
	default:
	}
	items, err := e.readyMedia(ctx, opts.Items)
	if err != nil {
		p.set("waiting", err.Error())
		return err
	}

	// Where to start.
	p.mu.Lock()
	ids := make([]string, len(items))
	for i, m := range items {
		ids[i] = m.ID
	}
	switch opts.Start {
	case "resume":
		if !sameSet(p.order, ids) {
			p.order, p.index, p.posMS = playOrder(ids, opts.Shuffle), 0, 0
		}
	case "live":
		p.order = ids // a fixed order: the position follows the clock
		p.index, p.posMS = livePosition(items, time.Since(time.UnixMilli(cfg.UpdatedAt)), opts.AtEnd == "loop")
	default:
		p.order, p.index, p.posMS = playOrder(ids, opts.Shuffle), 0, 0
	}
	p.mu.Unlock()
	byID := map[string]*store.MediaItem{}
	for _, m := range items {
		byID[m.ID] = m
	}

	var prev *core.Source
	defer func() {
		if prev != nil {
			in.detach(prev)
		}
	}()
	failures := 0
	for {
		p.mu.Lock()
		if p.index >= len(p.order) {
			if opts.AtEnd == "stop" {
				p.state, p.cur, p.posMS = "finished", nil, 0
				p.mu.Unlock()
				if prev != nil {
					in.detach(prev) // off air: failover or the end of the stream takes over
					prev = nil
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case cmd := <-p.kick:
					if cmd == "restart" || cmd == "next" {
						p.mu.Lock()
						p.index, p.posMS = 0, 0
						p.mu.Unlock()
					}
					continue
				}
			}
			p.index = 0
			if opts.Shuffle && opts.Start != "live" {
				p.order = playOrder(p.order, true)
			}
		}
		m := byID[p.order[p.index]]
		pos := time.Duration(p.posMS) * time.Millisecond
		p.cur, p.state, p.err = m, "playing", ""
		p.started = time.Now().Add(-pos)
		p.mu.Unlock()

		ictx, stop := context.WithCancel(ctx)
		kicked := make(chan string, 1)
		go func() {
			select {
			case c := <-p.kick:
				kicked <- c
				stop()
			case <-ictx.Done():
				kicked <- ""
			}
		}()
		src, err := e.playItem(ictx, m, pos, func(tracks []*core.Track) (*core.Source, error) {
			s, err := attach(tracks)
			if err == nil && prev != nil {
				in.detach(prev)
			}
			return s, err
		})
		stop()
		cmd := <-kicked
		if src != nil {
			prev = src
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p.mu.Lock()
		p.posMS = 0
		switch {
		case cmd == "restart":
			p.index = 0
			if opts.Shuffle && opts.Start != "live" {
				p.order = playOrder(p.order, true)
			}
		default:
			p.index++
		}
		p.mu.Unlock()
		if err != nil && cmd == "" {
			failures++
			e.log.Warn("file playback failed", "input", cfg.Slug, "media", m.ID, "err", err)
			p.set("playing", fmt.Sprintf("%s: %v", m.Name, err))
			if failures >= len(items) {
				return fmt.Errorf("no file in the playlist would play: %w", err)
			}
			continue
		}
		failures = 0
	}
}

// playItem copies one prepared file into the input in real time, from pos.
func (e *Engine) playItem(ctx context.Context, m *store.MediaItem, pos time.Duration, attach AttachFunc) (*core.Source, error) {
	path := e.MediaFile(m)
	if path == "" {
		return nil, errors.New("file is not ready")
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-readrate", "1", "-readrate_initial_burst", "0.5"}
	if pos > 0 {
		args = append(args, "-ss", strconv.FormatFloat(pos.Seconds(), 'f', 3, 64))
	}
	args = append(args, "-i", path, "-map", "0:v:0?", "-map", "0:a:0?", "-c", "copy",
		"-f", "mpegts", "-muxdelay", "0", "-muxpreload", "0", "pipe:1")
	cmd := exec.CommandContext(ctx, e.cfg.FFmpeg, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &tailBuffer{max: 2048}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("cannot start ffmpeg (%s): %w", e.cfg.FFmpeg, err)
	}
	var src *core.Source
	rerr := mux.ReadTS(bufio.NewReaderSize(stdout, 256*1024), func(tracks []*core.Track) (*core.Source, error) {
		s, err := attach(tracks)
		src = s
		return s, err
	})
	werr := cmd.Wait()
	if ctx.Err() != nil {
		return src, nil
	}
	if werr != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return src, errors.New(msg)
		}
		return src, werr
	}
	if src == nil && rerr != nil {
		return nil, rerr
	}
	return src, nil
}

// readyMedia loads a playlist's items in order, skipping files that are missing or not ready.
func (e *Engine) readyMedia(ctx context.Context, ids []string) ([]*store.MediaItem, error) {
	var out []*store.MediaItem
	pending := 0
	for _, id := range ids {
		m, err := e.st.GetMedia(ctx, id)
		if err != nil {
			continue
		}
		if m.Status == "processing" {
			pending++
		}
		if m.Status == "ready" && m.DurationMS > 0 {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		if pending > 0 {
			return nil, errors.New("waiting for the playlist's files to finish preparing")
		}
		return nil, errors.New("the playlist has no playable files")
	}
	return out, nil
}

// livePosition finds where a playlist that started `since` ago is now.
func livePosition(items []*store.MediaItem, since time.Duration, loop bool) (int, int64) {
	var total int64
	for _, m := range items {
		total += m.DurationMS
	}
	t := max(0, since.Milliseconds())
	if total <= 0 {
		return 0, 0
	}
	if loop {
		t %= total
	} else if t >= total {
		return len(items), 0
	}
	for i, m := range items {
		if t < m.DurationMS {
			if m.DurationMS-t < 500 { // too close to the end to bother seeking
				return (i + 1) % max(1, len(items)), 0
			}
			return i, t
		}
		t -= m.DurationMS
	}
	return 0, 0
}

func playOrder(ids []string, shuffle bool) []string {
	out := append([]string(nil), ids...)
	if shuffle {
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	}
	return out
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		if seen[s] == 0 {
			return false
		}
		seen[s]--
	}
	return true
}
