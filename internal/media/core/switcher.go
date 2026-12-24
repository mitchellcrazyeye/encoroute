package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Switcher owns an input's program stream. Sources (the live ingest, a backup input, a slate)
// register with it, one of them is on air, and everything downstream reads the program, never a
// raw source. The switcher rewrites timestamps into one continuous timeline, so when a publisher
// drops and reconnects, or a backup or slate takes over, connected outputs (and the CDNs behind
// them) see a stream that simply continues.
//
// Switches happen on keyframes: Activate marks a source as pending and the current source stays
// on air until the pending one delivers a keyframe.
type Switcher struct {
	Name string

	mu       sync.Mutex
	program  *Stream
	active   *Source
	pending  *Source
	lastDTS  []time.Duration // last output DTS per program track
	haveLast bool
	changed  chan struct{} // closed and replaced whenever the program stream or on-air source changes

	// OnProgram, if set, is called (with the switcher locked) when a new program stream is
	// created, before its first unit is written.
	OnProgram func(*Stream)
}

// NewSwitcher creates a switcher.
func NewSwitcher(name string) *Switcher {
	return &Switcher{Name: name, changed: make(chan struct{})}
}

// timelineStart leaves headroom so audio slightly older than the first keyframe stays positive.
const timelineStart = time.Second

// Source is one feed into a switcher.
type Source struct {
	sw      *Switcher
	Label   string // primary | backup | slate | ...
	tracks  []*Track
	video   int
	started bool
	offset  time.Duration
	gone    bool

	lastWrite atomic.Int64 // unix nanos of the last unit received (on air or not)
	firstKey  atomic.Int64 // unix nanos of the first keyframe received
	bytes     atomic.Uint64
}

// Add registers a source without putting it on air.
func (sw *Switcher) Add(label string, tracks []*Track) *Source {
	src := &Source{sw: sw, Label: label, tracks: append([]*Track(nil), tracks...), video: -1}
	for i, t := range tracks {
		if t.Kind == Video {
			src.video = i
			break
		}
	}
	return src
}

// Attach registers a source and switches to it.
func (sw *Switcher) Attach(label string, tracks []*Track) *Source {
	src := sw.Add(label, tracks)
	sw.Activate(src)
	return src
}

// Activate switches to src at its next keyframe. Until then the current source stays on air.
func (sw *Switcher) Activate(src *Source) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if src.gone || sw.active == src {
		if sw.pending != nil && sw.active == src {
			sw.pending = nil
		}
		return
	}
	src.started = false
	sw.pending = src
	sw.notifyLocked()
}

// Active returns the source on air (nil if none) and the pending one.
func (sw *Switcher) Active() (active, pending *Source) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.active, sw.pending
}

// takeOverLocked puts the pending source on air. A source with a different track layout starts a
// new program (current readers end and reconnect with the new layout).
func (sw *Switcher) takeOverLocked(src *Source) (old *Stream) {
	if sw.program == nil || !layoutMatches(sw.program.Tracks(), src.tracks) {
		old = sw.program
		sw.program = NewStream(sw.Name, src.tracks)
		if sw.OnProgram != nil {
			sw.OnProgram(sw.program)
		}
		sw.lastDTS = make([]time.Duration, len(src.tracks))
		sw.haveLast = false
	}
	sw.active, sw.pending = src, nil
	sw.notifyLocked()
	return old
}

func layoutMatches(a, b []*Track) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Compatible(b[i]) {
			return false
		}
	}
	return true
}

func (sw *Switcher) notifyLocked() {
	close(sw.changed)
	sw.changed = make(chan struct{})
}

// Program returns the current program stream (nil until the first source goes on air) and
// whether a source is on air.
func (sw *Switcher) Program() (*Stream, bool) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.program, sw.active != nil
}

// WaitProgram blocks until a program stream exists (and, if live is true, a source is on air).
func (sw *Switcher) WaitProgram(ctx context.Context, live bool) (*Stream, error) {
	for {
		sw.mu.Lock()
		p, ch, ok := sw.program, sw.changed, sw.active != nil
		sw.mu.Unlock()
		if p != nil && (ok || !live) {
			return p, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ch:
		}
	}
}

// Changed returns a channel closed at the next program or on-air change.
func (sw *Switcher) Changed() <-chan struct{} {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.changed
}

// Close ends the program stream.
func (sw *Switcher) Close() {
	sw.mu.Lock()
	p := sw.program
	sw.program, sw.active, sw.pending = nil, nil, nil
	sw.notifyLocked()
	sw.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// Detach removes the source. The program stays open so outputs keep their connections.
func (src *Source) Detach() {
	sw := src.sw
	sw.mu.Lock()
	defer sw.mu.Unlock()
	src.gone = true
	if sw.pending == src {
		sw.pending = nil
		sw.notifyLocked()
	}
	if sw.active == src {
		sw.active = nil
		sw.notifyLocked()
	}
}

// UpdateTrack replaces a track's parameters (a relayed stream's new SPS, say); the program picks
// them up with the next unit on that track.
func (src *Source) UpdateTrack(i int, t *Track) {
	src.sw.mu.Lock()
	if i >= 0 && i < len(src.tracks) {
		src.tracks[i] = t
	}
	src.sw.mu.Unlock()
}

// Tracks returns the source's tracks as first announced.
func (src *Source) Tracks() []*Track { return src.tracks }

// LastWrite is when the source last delivered a unit (zero if never).
func (src *Source) LastWrite() time.Time {
	if n := src.lastWrite.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

// FirstKey is when the source delivered its first keyframe (zero if not yet).
func (src *Source) FirstKey() time.Time {
	if n := src.firstKey.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

// Bytes is the payload received so far.
func (src *Source) Bytes() uint64 { return src.bytes.Load() }

// Gone reports whether the source was detached.
func (src *Source) Gone() bool {
	src.sw.mu.Lock()
	defer src.sw.mu.Unlock()
	return src.gone
}

// WriteVideo is a convenience for ingests: it normalises parameter sets, detects keyframes and writes.
func (src *Source) WriteVideo(track int, pts, dts time.Duration, au [][]byte) {
	if track < 0 || track >= len(src.tracks) || len(au) == 0 {
		return
	}
	t, au2 := NormalizeVideo(src.tracks[track], au)
	if t != src.tracks[track] {
		src.sw.mu.Lock()
		src.tracks[track] = t
		src.sw.mu.Unlock()
	}
	src.Write(&Unit{Track: track, PTS: pts, DTS: dts, NTP: time.Now(), Key: IsKey(t.Codec, au2), Data: au2})
}

// WriteAudio writes one audio frame (AAC access unit or Opus packet).
func (src *Source) WriteAudio(track int, pts time.Duration, frame []byte) {
	if track < 0 || track >= len(src.tracks) || len(frame) == 0 {
		return
	}
	src.Write(&Unit{Track: track, PTS: pts, DTS: pts, NTP: time.Now(), Key: true, Data: [][]byte{frame}})
}

// Write publishes a unit with source timestamps. Called from the source's single goroutine.
func (src *Source) Write(u *Unit) {
	now := time.Now().UnixNano()
	src.lastWrite.Store(now)
	src.bytes.Add(uint64(u.Size()))
	isStart := src.video < 0 || (u.Track == src.video && u.Key)
	if isStart && u.Track == src.video {
		src.firstKey.CompareAndSwap(0, now)
	}
	sw := src.sw
	sw.mu.Lock()
	var old *Stream
	if sw.pending == src && isStart {
		old = sw.takeOverLocked(src)
	}
	if sw.active != src || sw.program == nil {
		sw.mu.Unlock()
		return
	}
	prog := sw.program
	disc := false
	if !src.started {
		if !isStart {
			sw.mu.Unlock()
			return // start on a keyframe
		}
		if sw.haveLast {
			// Continue the program timeline one frame after the last unit.
			var last time.Duration
			for _, d := range sw.lastDTS {
				if d > last {
					last = d
				}
			}
			src.offset = last + 40*time.Millisecond - u.DTS
			disc = true
		} else {
			src.offset = timelineStart - u.DTS
		}
		src.started = true
		// Bring program parameter sets in line with this source.
		for i, t := range src.tracks {
			if pt := prog.Tracks()[i]; !pt.SameParams(t) {
				prog.UpdateTrack(i, t)
			}
		}
	}
	out := *u // u may be shared with other readers (relays): never modify it
	out.Discontinuity = out.Discontinuity || disc
	out.PTS += src.offset
	out.DTS += src.offset
	if u.Track < len(sw.lastDTS) {
		if sw.haveLast && out.DTS < sw.lastDTS[u.Track] && !out.Discontinuity {
			sw.mu.Unlock()
			return // never let time run backwards on a track
		}
		sw.lastDTS[u.Track] = out.DTS
	}
	sw.haveLast = true
	if t := src.tracks[u.Track]; t.Kind == Video && !prog.Tracks()[u.Track].SameParams(t) {
		prog.UpdateTrack(u.Track, t)
	}
	sw.mu.Unlock()
	if old != nil {
		old.Close()
	}
	prog.Write(&out)
}
