package engine

import (
	"math"
	"time"
)

// Point is one second of telemetry for dashboard sparklines.
type Point struct {
	T    int64   `json:"t"` // unix ms
	Kbps float64 `json:"kbps"`
	FPS  float64 `json:"fps"`
	Live bool    `json:"live"`
}

const historyLen = 3600 // 1 h at 1 s

// history is a ring of the last hour of samples.
type history struct {
	buf  []Point
	next int
	full bool
}

func (h *history) add(now time.Time, st Stats) {
	if h.buf == nil {
		h.buf = make([]Point, historyLen)
	}
	h.buf[h.next] = Point{T: now.UnixMilli(), Kbps: math.Round(st.BitrateKbps*10) / 10, FPS: math.Round(st.FPS*10) / 10, Live: st.Live}
	h.next = (h.next + 1) % historyLen
	if h.next == 0 {
		h.full = true
	}
}

// since returns the points newer than t (unix ms), oldest first.
func (h *history) since(t int64) []Point {
	out := []Point{}
	if h.buf == nil {
		return out
	}
	start, n := 0, h.next
	if h.full {
		start, n = h.next, historyLen
	}
	for i := 0; i < n; i++ {
		p := h.buf[(start+i)%historyLen]
		if p.T > t {
			out = append(out, p)
		}
	}
	return out
}

// History returns the input's telemetry for the last `seconds` seconds.
func (in *Input) History(seconds int) []Point {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.hist.since(time.Now().Add(-time.Duration(seconds) * time.Second).UnixMilli())
}

// bitrateDrop raises stream.bitrate_drop when the bitrate stays below half of its 30 s moving
// average for 10 s, and re-arms once it recovers to 80 %.
type bitrateDrop struct {
	avg      float64
	samples  int
	lowSince time.Time
	raised   bool
}

const (
	dropRatio   = 0.5
	dropFor     = 10 * time.Second
	recoverRate = 0.8
)

func (d *bitrateDrop) check(now time.Time, kbps float64) map[string]any {
	d.samples++
	if d.samples < 15 { // learn a baseline first
		d.avg += (kbps - d.avg) / float64(d.samples)
		return nil
	}
	base := d.avg
	low := kbps < base*dropRatio && base > 50
	if !low {
		// Only healthy samples move the baseline, so a long drop does not become the new normal.
		d.avg += (kbps - d.avg) / 30
		d.lowSince = time.Time{}
		if kbps >= base*recoverRate {
			d.raised = false
		}
		return nil
	}
	if d.lowSince.IsZero() {
		d.lowSince = now
	}
	if d.raised || now.Sub(d.lowSince) < dropFor {
		return nil
	}
	d.raised = true
	return map[string]any{"bitrate_kbps": math.Round(kbps), "average_kbps": math.Round(base),
		"percent": math.Round(kbps / base * 100), "for_s": int(now.Sub(d.lowSince).Seconds())}
}
