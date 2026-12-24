package engine

import (
	"net"
	"net/url"
	"strings"

	"signalmedia.live/encoroute/internal/store"
)

// hostPort renders host:port, leaving out the protocol's default port.
func (e *Engine) hostPort(addr, defPort string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || port == defPort {
		return e.cfg.Domain
	}
	return net.JoinHostPort(e.cfg.Domain, port)
}

func (e *Engine) httpBase() string {
	if e.cfg.PublicURL != "" {
		return strings.TrimRight(e.cfg.PublicURL, "/")
	}
	return "https://" + e.cfg.Domain
}

// IngestURL is one way to publish into an input.
type IngestURL struct {
	Protocol string `json:"protocol"`
	URL      string `json:"url"`
	// For encoders (OBS, vMix) that split server and stream key.
	Server    string `json:"server,omitempty"`
	StreamKey string `json:"stream_key,omitempty"`
	Note      string `json:"note,omitempty"`
}

// IngestURLs lists publish URLs for a push input. key is the plaintext stream key if known
// (only right after creation or rotation); otherwise a placeholder is used.
func (e *Engine) IngestURLs(in *store.Input, key string) []IngestURL {
	if in.Mode != "push" {
		return nil
	}
	k := key
	if k == "" {
		k = "<stream-key>"
	}
	var out []IngestURL
	if e.cfg.RTMPAddr != "" {
		srv := "rtmp://" + e.hostPort(e.cfg.RTMPAddr, "1935") + "/live"
		out = append(out, IngestURL{Protocol: "rtmp", URL: srv + "/" + k, Server: srv, StreamKey: k})
	}
	if e.cfg.RTMPSAddr != "" {
		srv := "rtmps://" + e.hostPort(e.cfg.RTMPSAddr, "443") + "/live"
		out = append(out, IngestURL{Protocol: "rtmps", URL: srv + "/" + k, Server: srv, StreamKey: k})
	}
	if e.cfg.SRTAddr != "" {
		out = append(out, IngestURL{Protocol: "srt", URL: "srt://" + e.hostPort(e.cfg.SRTAddr, "") +
			"?streamid=publish:" + k + "&latency=200000", Note: "SRT caller mode; latency is in microseconds"})
	}
	if e.cfg.RTSPAddr != "" {
		out = append(out, IngestURL{Protocol: "rtsp", URL: "rtsp://" + e.hostPort(e.cfg.RTSPAddr, "554") + "/live/" + k,
			Note: "RTSP ANNOUNCE/RECORD"})
	}
	out = append(out, IngestURL{Protocol: "whip", URL: e.httpBase() + "/whip/" + in.Slug, StreamKey: k,
		Note: "Send the stream key as the Bearer token"})
	return out
}

// PlaybackURL is where a pull output can be watched.
type PlaybackURL struct {
	Protocol string `json:"protocol"`
	URL      string `json:"url"`
	Note     string `json:"note,omitempty"`
}

// PlaybackURLs lists URLs for a pull output; token is appended when the output requires one.
func (e *Engine) PlaybackURLs(o *store.Output, token string) []PlaybackURL {
	if o.Mode != "pull" {
		return nil
	}
	q := ""
	if o.Access == "token" {
		t := token
		if t == "" {
			t = "<token>"
		}
		q = "?token=" + url.QueryEscape(t)
		if token == "" {
			q = "?token=<token>"
		}
	}
	switch o.Protocol {
	case "rtmp", "rtmps":
		var out []PlaybackURL
		if e.cfg.RTMPAddr != "" {
			out = append(out, PlaybackURL{Protocol: "rtmp", URL: "rtmp://" + e.hostPort(e.cfg.RTMPAddr, "1935") + "/play/" + o.ID + q})
		}
		if e.cfg.RTMPSAddr != "" {
			out = append(out, PlaybackURL{Protocol: "rtmps", URL: "rtmps://" + e.hostPort(e.cfg.RTMPSAddr, "443") + "/play/" + o.ID + q})
		}
		return out
	case "rtsp", "rtsps":
		var out []PlaybackURL
		if e.cfg.RTSPAddr != "" {
			out = append(out, PlaybackURL{Protocol: "rtsp", URL: "rtsp://" + e.hostPort(e.cfg.RTSPAddr, "554") + "/play/" + o.ID + q})
		}
		if e.cfg.RTSPSAddr != "" {
			out = append(out, PlaybackURL{Protocol: "rtsps", URL: "rtsps://" + e.hostPort(e.cfg.RTSPSAddr, "322") + "/play/" + o.ID + q})
		}
		return out
	case "srt":
		sid := "read:" + o.ID
		if o.Access == "token" {
			t := token
			if t == "" {
				t = "<token>"
			}
			sid += ":" + t
		}
		return []PlaybackURL{{Protocol: "srt", URL: "srt://" + e.hostPort(e.cfg.SRTAddr, "") + "?streamid=" + sid}}
	case "hls", "llhls":
		return []PlaybackURL{{Protocol: o.Protocol, URL: e.httpBase() + "/hls/" + o.ID + "/index.m3u8" + q}}
	case "whep":
		return []PlaybackURL{{Protocol: "whep", URL: e.httpBase() + "/whep/" + o.ID + q,
			Note: "WHEP endpoint; the token may also be sent as a Bearer token"}}
	}
	return nil
}

// HTTPBase is the public base URL for links (no trailing slash).
func (e *Engine) HTTPBase() string { return e.httpBase() }
