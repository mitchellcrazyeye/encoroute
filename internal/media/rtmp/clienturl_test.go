package rtmp

import (
	"net/url"
	"testing"
)

func TestClientURL(t *testing.T) {
	for _, c := range []struct{ in, path, frag string }{
		{"rtmp://a.rtmp.youtube.com/live2/abcd-efgh-ijkl", "/live2", "abcd-efgh-ijkl"},
		{"rtmps://live-api-s.facebook.com:443/rtmp/FB-123?s_bl=1&a=b", "/rtmp", "FB-123?s_bl=1&a=b"},
		{"rtmp://host/app/inst/stream", "/app/inst", "stream"},
		{"rtmp://host/live", "/live", ""},
	} {
		u, _ := url.Parse(c.in)
		got := clientURL(u)
		if got.Path != c.path || got.Fragment != c.frag || got.RawQuery != "" {
			t.Errorf("%s: path %q frag %q query %q", c.in, got.Path, got.Fragment, got.RawQuery)
		}
	}
}
