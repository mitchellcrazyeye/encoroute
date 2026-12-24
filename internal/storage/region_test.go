package storage

import "testing"

func TestEffectiveRegion(t *testing.T) {
	for _, c := range []struct{ region, host, want string }{
		{"auto", "s3.us-east-005.backblazeb2.com", "us-east-005"},
		{"", "s3.eu-west-2.amazonaws.com", "eu-west-2"},
		{"auto", "abc123.r2.cloudflarestorage.com", "auto"},
		{"", "s3dev:8333", ""},
		{"us-west-004", "s3.us-east-005.backblazeb2.com", "us-west-004"},
	} {
		if got := EffectiveRegion(c.region, c.host); got != c.want {
			t.Errorf("EffectiveRegion(%q, %q) = %q, want %q", c.region, c.host, got, c.want)
		}
	}
}
