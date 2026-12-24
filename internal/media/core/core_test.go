package core

import (
	"context"
	"testing"
	"time"
)

var (
	testSPS = []byte{0x67, 0x42, 0xc0, 0x1f}
	testPPS = []byte{0x68, 0xce, 0x3c, 0x80}
	idr     = []byte{0x65, 0x88, 0x84}
	pslice  = []byte{0x41, 0x9a, 0x02}
)

func tracks() []*Track {
	return []*Track{
		{Kind: Video, Codec: H264, ClockRate: 90000, SPS: testSPS, PPS: testPPS},
		{Kind: Audio, Codec: AAC, ClockRate: 48000, SampleRate: 48000, ChannelCount: 2},
	}
}

func frame(i int) *Unit {
	key := i%30 == 0
	d := []byte{0x41}
	if key {
		d = idr
	}
	return &Unit{Track: 0, PTS: time.Duration(i) * 33 * time.Millisecond, DTS: time.Duration(i) * 33 * time.Millisecond, Key: key, Data: [][]byte{d}}
}

func TestFanOutAndGOPReplay(t *testing.T) {
	s := NewStream("x", tracks())
	a := s.AddReader(ReaderOptions{Name: "a"})
	for i := 0; i < 45; i++ { // keyframes at 0 and 30
		s.Write(frame(i))
	}
	if got := len(a.C()); got != 45 {
		t.Fatalf("reader a got %d units, want 45", got)
	}
	// A late reader replays the cached GOP (from the keyframe at 30).
	b := s.AddReader(ReaderOptions{Name: "b", StartMode: StartFromGOP})
	if got := len(b.C()); got != 15 {
		t.Fatalf("late reader replayed %d units, want 15", got)
	}
	if u := <-b.C(); !u.Key {
		t.Fatal("replay did not start on a keyframe")
	}
	// StartAtNextKey waits for a live keyframe.
	c := s.AddReader(ReaderOptions{Name: "c", StartMode: StartAtNextKey})
	for i := 45; i < 61; i++ {
		s.Write(frame(i))
	}
	if got := len(c.C()); got != 1 {
		t.Fatalf("next-key reader got %d units, want 1 (the keyframe at 60)", got)
	}
	if s.ReaderCount() != 3 {
		t.Fatal("reader count")
	}
	b.Close()
	if s.ReaderCount() != 2 {
		t.Fatal("close did not detach")
	}
	s.Close()
	select {
	case <-a.Done():
	default:
		t.Fatal("stream close did not end readers")
	}
}

func TestSlowReaderResyncsAtKeyframe(t *testing.T) {
	s := NewStream("x", tracks())
	slow := s.AddReader(ReaderOptions{Name: "slow", Buffer: 10, StartMode: StartNow})
	fast := s.AddReader(ReaderOptions{Name: "fast", Buffer: 1000, StartMode: StartNow})
	for i := 0; i < 100; i++ {
		s.Write(frame(i))
	}
	if len(fast.C()) != 100 {
		t.Fatal("fast reader was affected by the slow one")
	}
	if slow.Dropped() == 0 || slow.Resyncs() == 0 {
		t.Fatal("slow reader did not drop/resync")
	}
	// Drain the 10 buffered; the next unit it receives must be a keyframe.
	for len(slow.C()) > 0 {
		<-slow.C()
	}
	s.Write(frame(100)) // not a key
	s.Write(frame(120)) // key
	if u := <-slow.C(); !u.Key {
		t.Fatal("slow reader resumed on a non-keyframe")
	}
}

func TestSwitcherContinuity(t *testing.T) {
	sw := NewSwitcher("in")
	src := sw.Attach("primary", tracks())
	if p, _ := sw.Program(); p != nil {
		t.Fatal("program created before the first keyframe")
	}
	// First source starts at an arbitrary timestamp; output starts at timelineStart.
	src.WriteVideo(0, 10*time.Second, 10*time.Second, [][]byte{pslice}) // dropped: not a keyframe
	src.WriteVideo(0, 10*time.Second+33*time.Millisecond, 10*time.Second+33*time.Millisecond, [][]byte{idr})
	prog, ok := sw.Program()
	if !ok || prog == nil {
		t.Fatal("no program after keyframe")
	}
	r := prog.AddReader(ReaderOptions{StartMode: StartFromGOP, Buffer: 1000})
	src.WriteAudio(1, 10*time.Second+40*time.Millisecond, []byte{1, 2})
	if len(r.C()) != 2 {
		t.Fatalf("got %d units, want 2", len(r.C()))
	}
	u := <-r.C()
	if u.PTS != timelineStart || !u.Key {
		t.Fatalf("first unit pts %v key %v", u.PTS, u.Key)
	}
	// The IDR had no SPS/PPS in-band; the switcher's ingest helper prepended them.
	if len(u.Data) != 3 || u.Data[0][0] != 0x67 || u.Data[1][0] != 0x68 {
		t.Fatalf("parameter sets not injected: %x", u.Data)
	}
	<-r.C()

	// A pending source does not go on air until its keyframe; the current one keeps playing.
	slate := sw.Add("slate", tracks())
	sw.Activate(slate)
	slate.WriteVideo(0, 0, 0, [][]byte{pslice})
	src.WriteAudio(1, 10*time.Second+60*time.Millisecond, []byte{3})
	if a, p := sw.Active(); a != src || p != slate {
		t.Fatal("switched before the pending source's keyframe")
	}
	if u := <-r.C(); u.Data[0][0] != 3 {
		t.Fatal("current source stopped before the switch")
	}
	slate.WriteVideo(0, 0, 0, [][]byte{idr})
	if a, _ := sw.Active(); a != slate {
		t.Fatal("pending source not on air after its keyframe")
	}
	u = <-r.C()
	if !u.Discontinuity || u.DTS <= timelineStart+60*time.Millisecond {
		t.Fatalf("timeline went backwards or no discontinuity: %v %v", u.DTS, u.Discontinuity)
	}
	src.WriteAudio(1, 11*time.Second, []byte{4}) // off air: ignored
	if len(r.C()) != 0 {
		t.Fatal("off-air source reached the program")
	}
	if src.LastWrite().IsZero() || src.Bytes() == 0 {
		t.Fatal("source health not tracked")
	}

	// An incompatible layout replaces the program and ends old readers.
	op := sw.Attach("primary", []*Track{{Kind: Audio, Codec: Opus, ClockRate: 48000}})
	op.WriteAudio(0, 0, []byte{9})
	select {
	case <-r.Done():
	default:
		t.Fatal("old reader not ended on layout change")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := sw.WaitProgram(ctx, true); err != nil {
		t.Fatal(err)
	}
	op.Detach()
	if _, live := sw.Program(); live {
		t.Fatal("still live after detach")
	}
}

func TestTicks(t *testing.T) {
	d := 100*time.Hour + 123*time.Millisecond
	if got := TicksToDuration(DurationToTicks(d, 90000), 90000); got != d {
		t.Fatalf("round trip %v != %v", got, d)
	}
	if DurationToTicks(time.Second, 48000) != 48000 {
		t.Fatal("ticks")
	}
}
