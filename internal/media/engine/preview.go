package engine

import (
	"strings"
	"time"

	"signalmedia.live/encoroute/internal/store"
)

// Dashboard previews are passthrough playback endpoints for an input that need no output in the
// database. Their ids are "pv<protocol>-<input id>" (e.g. pvwhep-01J…), always token-protected.
// A preview never encodes video: an input WebRTC cannot carry falls back to LL-HLS.

// PreviewID is the playback id of an input's preview over protocol (whep or llhls).
func PreviewID(protocol, inputID string) string { return "pv" + protocol + "-" + inputID }

func (e *Engine) previewLocked(id string) *Output {
	rest, ok := strings.CutPrefix(id, "pv")
	if !ok {
		return nil
	}
	proto, inID, ok := strings.Cut(rest, "-")
	if !ok || (proto != "whep" && proto != "llhls") {
		return nil
	}
	in := e.inputs[inID]
	if in == nil {
		delete(e.preview, id)
		return nil
	}
	on := in.Config().Enabled
	if o := e.preview[id]; o != nil && o.in == in && o.inOn == on {
		return o
	}
	now := time.Now().UnixMilli()
	cfg := &store.Output{ID: id, Name: "Dashboard preview", Mode: "pull", Protocol: proto, Access: "token", Enabled: true,
		CreatedAt: now, UpdatedAt: now}
	o := newOutput(e, cfg, &store.Route{ID: "preview", InputID: inID, Enabled: true, UpdatedAt: now}, nil, in)
	o.state = "ready"
	e.preview[id] = o
	return o
}

// Preview returns signed preview URLs for an input, valid for ttl.
func (e *Engine) Preview(inputID string, ttl time.Duration) (map[string]any, error) {
	if e.Input(inputID) == nil {
		return nil, ErrNotFound
	}
	base := e.httpBase()
	whep, exp := e.PlaybackToken(PreviewID("whep", inputID), ttl)
	hls, _ := e.PlaybackToken(PreviewID("llhls", inputID), ttl)
	return map[string]any{
		"whep_url":   base + "/whep/" + PreviewID("whep", inputID) + "?token=" + whep,
		"llhls_url":  base + "/hls/" + PreviewID("llhls", inputID) + "/index.m3u8?token=" + hls,
		"expires_at": exp.UnixMilli(),
	}, nil
}
