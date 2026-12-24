// Package secrets encrypts values at rest (CDN stream keys, S3 credentials, notifier tokens)
// with AES-256-GCM under the master key, and derives sub-keys from it.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/hkdf"
)

const blobVersion = 1

// Box seals and opens secrets. The additional data (aad) binds a ciphertext to its
// location (for example "storage_targets.secret_key:<id>") so it cannot be swapped between rows.
type Box struct {
	key   []byte
	aead  cipher.AEAD
	keyID string
}

// New creates a Box from a 32-byte master key.
func New(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("master key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(key)
	k := make([]byte, 32)
	copy(k, key)
	return &Box{key: k, aead: aead, keyID: hex.EncodeToString(sum[:4])}, nil
}

// KeyID identifies the master key, stored next to ciphertexts to support rotation.
func (b *Box) KeyID() string { return b.keyID }

// Seal encrypts plain. Layout: version(1) | nonce(12) | ciphertext+tag.
func (b *Box) Seal(plain []byte, aad string) []byte {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic("secrets: crypto/rand failed: " + err.Error())
	}
	out := make([]byte, 0, 1+len(nonce)+len(plain)+b.aead.Overhead())
	out = append(out, blobVersion)
	out = append(out, nonce...)
	return b.aead.Seal(out, nonce, plain, []byte(aad))
}

// SealString is Seal for strings; an empty string returns nil (stored as NULL).
func (b *Box) SealString(plain, aad string) []byte {
	if plain == "" {
		return nil
	}
	return b.Seal([]byte(plain), aad)
}

// Open decrypts a blob produced by Seal.
func (b *Box) Open(blob []byte, aad string) ([]byte, error) {
	ns := b.aead.NonceSize()
	if len(blob) < 1+ns+b.aead.Overhead() || blob[0] != blobVersion {
		return nil, errors.New("secrets: malformed ciphertext")
	}
	plain, err := b.aead.Open(nil, blob[1:1+ns], blob[1+ns:], []byte(aad))
	if err != nil {
		return nil, errors.New("secrets: decryption failed (wrong master key or tampered data)")
	}
	return plain, nil
}

// OpenString is Open for strings; a nil blob returns "".
func (b *Box) OpenString(blob []byte, aad string) (string, error) {
	if len(blob) == 0 {
		return "", nil
	}
	p, err := b.Open(blob, aad)
	return string(p), err
}

// Derive returns n bytes derived from the master key for a purpose label (HKDF-SHA256).
func (b *Box) Derive(label string, n int) []byte {
	out := make([]byte, n)
	if _, err := io.ReadFull(hkdf.New(sha256.New, b.key, nil, []byte(label)), out); err != nil {
		panic("secrets: hkdf failed: " + err.Error())
	}
	return out
}

// GenerateKey returns a new random master key, base64 encoded.
func GenerateKey() string {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(k)
}

// ParseKey decodes a base64 (standard or URL-safe, padded or not) 32-byte key.
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if k, err := enc.DecodeString(s); err == nil && len(k) == 32 {
			return k, nil
		}
	}
	return nil, errors.New("master key must be 32 bytes encoded as base64 (generate one with `encoroute genkey`)")
}

// LoadOrCreateKeyFile reads a base64 key from path, creating it (mode 0600) if missing.
// created reports whether a new key was written.
func LoadOrCreateKeyFile(path string) (key []byte, created bool, err error) {
	data, err := os.ReadFile(path)
	if err == nil {
		k, err := ParseKey(string(data))
		return k, false, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	enc := GenerateKey()
	if err := os.WriteFile(path, []byte(enc+"\n"), 0o600); err != nil {
		return nil, false, err
	}
	k, err := ParseKey(enc)
	return k, true, err
}
