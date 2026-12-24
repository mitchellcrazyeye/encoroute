package secrets

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestSealOpen(t *testing.T) {
	k, err := ParseKey(GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := New(k)
	blob := b.Seal([]byte("rtmp-stream-key"), "outputs.stream_key:1")
	if bytes.Contains(blob, []byte("rtmp-stream-key")) {
		t.Fatal("plaintext visible in ciphertext")
	}
	got, err := b.Open(blob, "outputs.stream_key:1")
	if err != nil || string(got) != "rtmp-stream-key" {
		t.Fatalf("open: %q %v", got, err)
	}
	if _, err := b.Open(blob, "outputs.stream_key:2"); err == nil {
		t.Fatal("ciphertext moved to another row still decrypted")
	}
	blob[len(blob)-1] ^= 1
	if _, err := b.Open(blob, "outputs.stream_key:1"); err == nil {
		t.Fatal("tampered ciphertext decrypted")
	}
	other, _ := New(bytes.Repeat([]byte{7}, 32))
	if _, err := other.Open(b.Seal([]byte("x"), ""), ""); err == nil {
		t.Fatal("wrong key decrypted")
	}
	if b.SealString("", "a") != nil {
		t.Fatal("empty string should seal to nil")
	}
	if s, err := b.OpenString(nil, "a"); s != "" || err != nil {
		t.Fatal("nil blob should open to empty string")
	}
}

func TestDeriveIsStable(t *testing.T) {
	b, _ := New(bytes.Repeat([]byte{1}, 32))
	if !bytes.Equal(b.Derive("a", 32), b.Derive("a", 32)) || bytes.Equal(b.Derive("a", 32), b.Derive("b", 32)) {
		t.Fatal("derive not deterministic per label")
	}
}

func TestKeyFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "master.key")
	k1, created, err := LoadOrCreateKeyFile(p)
	if err != nil || !created || len(k1) != 32 {
		t.Fatalf("create: %v %v", created, err)
	}
	k2, created, err := LoadOrCreateKeyFile(p)
	if err != nil || created || !bytes.Equal(k1, k2) {
		t.Fatalf("reload: %v %v", created, err)
	}
	if _, err := ParseKey("too-short"); err == nil {
		t.Fatal("short key accepted")
	}
}
