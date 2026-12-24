package core

import (
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxGOPUnits      = 1200 // ~20 s of 60 fps video plus audio
	defaultReaderBuf = 512
)

// Stream fans out units to any number of readers. It has exactly one writer (the switcher
// or a generator) and never blocks on readers: a reader that falls behind loses units and
// resumes at the next keyframe, so one slow destination cannot affect the source or the others.
type Stream struct {
	Name string

	mu         sync.Mutex
	tracks     []*Track
	videoTrack int // index of the first video track, -1 if none
	readers    map[*Reader]struct{}
	gop        []*Unit // units since the last video keyframe (for instant start)
	closed     bool
	done       chan struct{}
	onReaders  func(n int)

	Stats *Stats
}

// NewStream creates a stream with the given tracks.
func NewStream(name string, tracks []*Track) *Stream {
	s := &Stream{Name: name, readers: map[*Reader]struct{}{}, done: make(chan struct{}), videoTrack: -1}
	s.setTracks(tracks)
	s.Stats = newStats(len(tracks))
	return s
}

func (s *Stream) setTracks(tracks []*Track) {
	s.tracks = append([]*Track(nil), tracks...)
	s.videoTrack = -1
	for i, t := range s.tracks {
		if t.Kind == Video {
			s.videoTrack = i
			break
		}
	}
}

// Tracks returns a snapshot of the current tracks.
func (s *Stream) Tracks() []*Track {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*Track(nil), s.tracks...)
}

// VideoTrack returns the index of the main video track, or -1.
func (s *Stream) VideoTrack() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.videoTrack
}

// UpdateTrack replaces track i (e.g. new parameter sets). The track must stay Compatible.
func (s *Stream) UpdateTrack(i int, t *Track) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= 0 && i < len(s.tracks) {
		s.tracks[i] = t
	}
}

// OnReaders sets a callback invoked with the reader count whenever it changes (demand tracking).
func (s *Stream) OnReaders(cb func(n int)) {
	s.mu.Lock()
	s.onReaders = cb
	s.mu.Unlock()
}

// ReaderCount returns the number of attached readers.
func (s *Stream) ReaderCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.readers)
}

// Write publishes a unit to every reader. Only one goroutine may call Write.
func (s *Stream) Write(u *Unit) {
	s.Stats.record(u)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.videoTrack >= 0 {
		if u.Track == s.videoTrack && u.Key {
			s.gop = []*Unit{u} // new slice: readers may still hold the old one
		} else if len(s.gop) > 0 && len(s.gop) < maxGOPUnits {
			s.gop = append(s.gop, u)
		}
	}
	for r := range s.readers {
		r.push(u)
	}
}

// Done is closed when the stream ends.
func (s *Stream) Done() <-chan struct{} { return s.done }

// Close ends the stream and every reader.
func (s *Stream) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	readers := s.readers
	s.readers = map[*Reader]struct{}{}
	cb := s.onReaders
	s.mu.Unlock()
	close(s.done)
	for r := range readers {
		r.end()
	}
	if cb != nil && len(readers) > 0 {
		cb(0)
	}
}

// ReaderOptions control how a reader starts.
type ReaderOptions struct {
	Name string
	// Buffer is the channel size (default 512 units).
	Buffer int
	// StartMode decides where reading begins.
	StartMode StartMode
}

// StartMode decides where a new reader begins.
type StartMode int

const (
	// StartFromGOP replays the cached GOP so the reader starts instantly on a keyframe
	// (RTMP, RTSP, SRT, HLS).
	StartFromGOP StartMode = iota
	// StartAtNextKey waits for the next live keyframe (WebRTC players handle a burst of old frames badly).
	StartAtNextKey
	// StartNow delivers the next unit whatever it is.
	StartNow
)

// AddReader attaches a reader. It returns nil if the stream is already closed.
func (s *Stream) AddReader(o ReaderOptions) *Reader {
	if o.Buffer <= 0 {
		o.Buffer = defaultReaderBuf
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	var replay []*Unit
	if o.StartMode == StartFromGOP {
		replay = s.gop
	}
	r := &Reader{
		Name:       o.Name,
		s:          s,
		ch:         make(chan *Unit, o.Buffer+len(replay)),
		done:       make(chan struct{}),
		videoTrack: s.videoTrack,
		waitKey:    s.videoTrack >= 0 && o.StartMode != StartNow && len(replay) == 0,
	}
	for _, u := range replay {
		r.ch <- u
	}
	s.readers[r] = struct{}{}
	n := len(s.readers)
	cb := s.onReaders
	s.mu.Unlock()
	if cb != nil {
		cb(n)
	}
	return r
}

func (s *Stream) removeReader(r *Reader) {
	s.mu.Lock()
	_, ok := s.readers[r]
	delete(s.readers, r)
	n := len(s.readers)
	cb := s.onReaders
	s.mu.Unlock()
	if ok && cb != nil {
		cb(n)
	}
}

// Reader receives units from a Stream.
type Reader struct {
	Name string

	s          *Stream
	ch         chan *Unit
	done       chan struct{}
	endOnce    sync.Once
	videoTrack int
	waitKey    bool // guarded by the stream lock (only touched in Write and AddReader)

	dropped atomic.Uint64
	resyncs atomic.Uint64
}

// push is called with the stream lock held.
func (r *Reader) push(u *Unit) {
	if r.waitKey {
		if u.Track != r.videoTrack || !u.Key {
			return
		}
		r.waitKey = false
	}
	select {
	case r.ch <- u:
	default:
		// Too slow: drop and resume cleanly at the next keyframe.
		r.dropped.Add(1)
		if r.videoTrack >= 0 {
			r.waitKey = true
			r.resyncs.Add(1)
		}
	}
}

// C delivers units.
func (r *Reader) C() <-chan *Unit { return r.ch }

// Done is closed when the stream ends or the reader is closed.
func (r *Reader) Done() <-chan struct{} { return r.done }

// Tracks returns the stream's current tracks.
func (r *Reader) Tracks() []*Track { return r.s.Tracks() }

// Dropped and Resyncs count units lost because the reader was too slow.
func (r *Reader) Dropped() uint64 { return r.dropped.Load() }
func (r *Reader) Resyncs() uint64 { return r.resyncs.Load() }

func (r *Reader) end() { r.endOnce.Do(func() { close(r.done) }) }

// Close detaches the reader.
func (r *Reader) Close() {
	r.s.removeReader(r)
	r.end()
}

// ── stats ───────────────────────────────────────────────────────────────────

// Stats are lock-free counters updated on every unit.
type Stats struct {
	Created time.Time
	tracks  []trackCounters
}

type trackCounters struct {
	bytes, units atomic.Uint64
	lastKeyPTS   atomic.Int64 // ns
	gop          atomic.Int64 // ns between the last two keyframes
	reordered    atomic.Bool  // PTS != DTS seen (B-frames)
	lastNTP      atomic.Int64 // unix ns of last unit
}

func newStats(n int) *Stats {
	return &Stats{Created: time.Now(), tracks: make([]trackCounters, n)}
}

func (st *Stats) record(u *Unit) {
	if u.Track < 0 || u.Track >= len(st.tracks) {
		return
	}
	tc := &st.tracks[u.Track]
	tc.bytes.Add(uint64(u.Size()))
	tc.units.Add(1)
	tc.lastNTP.Store(time.Now().UnixNano())
	if u.PTS != u.DTS {
		tc.reordered.Store(true)
	}
	if u.Key {
		if prev := tc.lastKeyPTS.Swap(int64(u.PTS)); prev != 0 && int64(u.PTS) > prev {
			tc.gop.Store(int64(u.PTS) - prev)
		}
	}
}

// Counters is a point-in-time copy of a track's counters.
type Counters struct {
	Bytes, Units uint64
	GOP          time.Duration
	Reordered    bool
	LastUnit     time.Time
}

// Snapshot copies the counters of every track.
func (st *Stats) Snapshot() []Counters {
	out := make([]Counters, len(st.tracks))
	for i := range st.tracks {
		tc := &st.tracks[i]
		out[i] = Counters{Bytes: tc.bytes.Load(), Units: tc.units.Load(), GOP: time.Duration(tc.gop.Load()),
			Reordered: tc.reordered.Load()}
		if ns := tc.lastNTP.Load(); ns > 0 {
			out[i].LastUnit = time.Unix(0, ns)
		}
	}
	return out
}
