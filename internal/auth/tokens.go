package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"signalmedia.live/encoroute/internal/ids"
)

// ── access tokens (JWT, EdDSA) ────────────────────────────────────────────────

const jwtIssuer = "encoroute"

// AccessClaims are the claims in a dashboard access token. sid is the refresh-token family (session).
type AccessClaims struct {
	Role string `json:"role"`
	SID  string `json:"sid"`
	jwt.RegisteredClaims
}

// Issuer signs and verifies short-lived access tokens. The key is derived from the master key,
// so tokens survive restarts without storing a separate signing key.
type Issuer struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
	ttl  time.Duration
}

func NewIssuer(seed []byte, ttl time.Duration) *Issuer {
	priv := ed25519.NewKeyFromSeed(seed)
	return &Issuer{priv: priv, pub: priv.Public().(ed25519.PublicKey), ttl: ttl}
}

func (i *Issuer) Issue(userID, role, sid string) (string, time.Time, error) {
	now := time.Now()
	exp := now.Add(i.ttl)
	claims := AccessClaims{
		Role: role,
		SID:  sid,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    jwtIssuer,
			Subject:   userID,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
			ExpiresAt: jwt.NewNumericDate(exp),
			ID:        ids.New(),
		},
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims).SignedString(i.priv)
	return s, exp, err
}

func (i *Issuer) Parse(token string) (*AccessClaims, error) {
	claims := &AccessClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return i.pub, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(jwtIssuer),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(5*time.Second),
	)
	if err != nil {
		return nil, err
	}
	if claims.Subject == "" || claims.SID == "" {
		return nil, fmt.Errorf("token missing subject or session")
	}
	return claims, nil
}

// ── refresh tokens (opaque, hashed at rest) ─────────────────────────────────

func newRefreshToken() (raw string, hash []byte) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, hashToken(raw)
}

func hashToken(raw string) []byte {
	s := sha256.Sum256([]byte(raw))
	return s[:]
}

// ── API keys ────────────────────────────────────────────────────────────────

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

const (
	apiKeyPrefixLen = 8
	apiKeySecretLen = 43 // ≈ 256 bits
)

// RandomBase62 returns n uniformly random base62 characters (rejection sampling, no modulo bias).
func RandomBase62(n int) string {
	out := make([]byte, 0, n)
	buf := make([]byte, n+n/2)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			panic(err)
		}
		for _, b := range buf {
			if b < 248 { // 248 = 4*62
				out = append(out, base62[b%62])
				if len(out) == n {
					break
				}
			}
		}
	}
	return string(out)
}

// GenerateAPIKey returns a new key "enc_<env>_<prefix>_<secret>" and its lookup prefix.
func GenerateAPIKey(env string) (full, prefix string) {
	prefix = RandomBase62(apiKeyPrefixLen)
	return fmt.Sprintf("enc_%s_%s_%s", env, prefix, RandomBase62(apiKeySecretLen)), prefix
}

// HashAPIKey is SHA-256 of the full key. Keys are 256-bit random, so a fast hash is sufficient.
func HashAPIKey(full string) []byte {
	s := sha256.Sum256([]byte(full))
	return s[:]
}

// ParseAPIKey splits a key into environment and prefix, validating its shape.
func ParseAPIKey(s string) (env, prefix string, ok bool) {
	parts := strings.Split(s, "_")
	if len(parts) != 4 || parts[0] != "enc" || (parts[1] != "live" && parts[1] != "test") {
		return "", "", false
	}
	if len(parts[2]) != apiKeyPrefixLen || len(parts[3]) != apiKeySecretLen || !isBase62(parts[2]) || !isBase62(parts[3]) {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func isBase62(s string) bool {
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune(base62, rune(s[i])) {
			return false
		}
	}
	return true
}

// ── WebSocket tickets ───────────────────────────────────────────────────────

// Tickets issues single-use, 30-second tickets so browsers can open a WebSocket without
// putting a long-lived token in the URL (browsers cannot set headers on WebSocket requests).
type Tickets struct {
	mu sync.Mutex
	m  map[string]ticket
}

type ticket struct {
	p   *Principal
	exp time.Time
}

func NewTickets() *Tickets { return &Tickets{m: map[string]ticket{}} }

const ticketTTL = 30 * time.Second

func (t *Tickets) Issue(p *Principal) (string, time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, v := range t.m {
		if now.After(v.exp) {
			delete(t.m, k)
		}
	}
	raw := RandomBase62(32)
	exp := now.Add(ticketTTL)
	t.m[raw] = ticket{p: p, exp: exp}
	return raw, exp
}

func (t *Tickets) Redeem(raw string) (*Principal, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.m[raw]
	delete(t.m, raw)
	if !ok || time.Now().After(v.exp) {
		return nil, false
	}
	return v.p, true
}
