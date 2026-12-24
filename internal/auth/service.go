// Package auth handles dashboard sessions (argon2id + JWT + rotating refresh tokens),
// API keys, scopes and roles.
package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/store"
)

var (
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrInvalidToken       = errors.New("invalid or expired token")
	ErrTokenReuse         = errors.New("refresh token reuse detected; session revoked")
)

// Service implements login, refresh, logout and request authentication.
type Service struct {
	st         *store.Store
	iss        *Issuer
	refreshTTL time.Duration
	log        *slog.Logger
}

func NewService(st *store.Store, iss *Issuer, refreshTTL time.Duration, log *slog.Logger) *Service {
	return &Service{st: st, iss: iss, refreshTTL: refreshTTL, log: log}
}

// Session is the result of a successful login or refresh.
type Session struct {
	AccessToken    string
	AccessExpires  time.Time
	RefreshToken   string
	RefreshExpires time.Time
	User           *store.User
}

func NormalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func (s *Service) Login(ctx context.Context, email, password, ua, ip string) (*Session, error) {
	u, err := s.st.GetUserByEmail(ctx, NormalizeEmail(email))
	if errors.Is(err, store.ErrNotFound) {
		_, _ = VerifyPassword(password, dummyHash())
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	ok, err := VerifyPassword(password, u.PasswordHash)
	if err != nil || !ok || u.Disabled {
		return nil, ErrInvalidCredentials
	}
	if err := s.st.TouchLogin(ctx, u.ID); err != nil {
		s.log.Warn("record login time", "err", err)
	}
	return s.newSession(ctx, u, ids.New(), ua, ip)
}

func (s *Service) newSession(ctx context.Context, u *store.User, family, ua, ip string) (*Session, error) {
	raw, hash := newRefreshToken()
	now := time.Now()
	rexp := now.Add(s.refreshTTL)
	if len(ua) > 256 {
		ua = ua[:256]
	}
	err := s.st.CreateRefreshToken(ctx, &store.RefreshToken{
		ID: ids.New(), UserID: u.ID, FamilyID: family, TokenHash: hash,
		UserAgent: ua, IP: ip, ExpiresAt: rexp.UnixMilli(), CreatedAt: now.UnixMilli(),
	})
	if err != nil {
		return nil, err
	}
	at, aexp, err := s.iss.Issue(u.ID, u.Role, family)
	if err != nil {
		return nil, err
	}
	return &Session{AccessToken: at, AccessExpires: aexp, RefreshToken: raw, RefreshExpires: rexp, User: u}, nil
}

// Refresh rotates a refresh token. Presenting an already-rotated token revokes the whole session,
// because it means the token was copied.
func (s *Service) Refresh(ctx context.Context, raw, ua, ip string) (*Session, error) {
	if raw == "" {
		return nil, ErrInvalidToken
	}
	rt, err := s.st.GetRefreshTokenByHash(ctx, hashToken(raw))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if rt.RevokedAt != nil {
		return nil, ErrInvalidToken
	}
	if rt.RotatedAt != nil {
		s.revokeForReuse(ctx, rt)
		return nil, ErrTokenReuse
	}
	if time.Now().UnixMilli() > rt.ExpiresAt {
		return nil, ErrInvalidToken
	}
	ok, err := s.st.MarkRefreshRotated(ctx, rt.ID)
	if err != nil {
		return nil, err
	}
	if !ok { // lost a race with another use of the same token
		s.revokeForReuse(ctx, rt)
		return nil, ErrTokenReuse
	}
	u, err := s.st.GetUser(ctx, rt.UserID)
	if err != nil || u.Disabled {
		_ = s.st.RevokeRefreshFamily(ctx, rt.FamilyID)
		return nil, ErrInvalidToken
	}
	return s.newSession(ctx, u, rt.FamilyID, ua, ip)
}

func (s *Service) revokeForReuse(ctx context.Context, rt *store.RefreshToken) {
	s.log.Warn("refresh token reuse; revoking session", "user_id", rt.UserID, "family", rt.FamilyID)
	if err := s.st.RevokeRefreshFamily(ctx, rt.FamilyID); err != nil {
		s.log.Error("revoke session", "err", err)
	}
}

// Logout revokes the session the refresh token belongs to.
func (s *Service) Logout(ctx context.Context, raw string) error {
	if raw == "" {
		return nil
	}
	rt, err := s.st.GetRefreshTokenByHash(ctx, hashToken(raw))
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.st.RevokeRefreshFamily(ctx, rt.FamilyID)
}

// Authenticate resolves a bearer credential: an API key (enc_...) or a dashboard access token.
func (s *Service) Authenticate(ctx context.Context, bearer, ip string) (*Principal, error) {
	if strings.HasPrefix(bearer, "enc_") {
		return s.authAPIKey(ctx, bearer, ip)
	}
	claims, err := s.iss.Parse(bearer)
	if err != nil {
		return nil, ErrInvalidToken
	}
	active, err := s.st.RefreshFamilyActive(ctx, claims.SID)
	if err != nil {
		return nil, err
	}
	if !active {
		return nil, ErrInvalidToken
	}
	// Load the user on every request so disabling a user or changing a role takes effect at once.
	u, err := s.st.GetUser(ctx, claims.Subject)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, ErrInvalidToken
	}
	return newPrincipal("user", u.ID, u.Email, u.Role, claims.SID, RoleScopes(u.Role)), nil
}

func (s *Service) authAPIKey(ctx context.Context, key, ip string) (*Principal, error) {
	_, prefix, ok := ParseAPIKey(key)
	if !ok {
		return nil, ErrInvalidToken
	}
	k, err := s.st.GetAPIKeyByPrefix(ctx, prefix)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(k.KeyHash, HashAPIKey(key)) != 1 {
		return nil, ErrInvalidToken
	}
	now := time.Now().UnixMilli()
	if k.RevokedAt != nil || (k.ExpiresAt != nil && now > *k.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	if len(k.AllowedCIDRs) > 0 && !ipAllowed(ip, k.AllowedCIDRs) {
		return nil, ErrInvalidToken
	}
	// Throttle last-used writes to once a minute per key.
	if k.LastUsedAt == nil || now-*k.LastUsedAt > 60_000 {
		if err := s.st.TouchAPIKey(ctx, k.ID, ip); err != nil {
			s.log.Warn("record api key use", "err", err)
		}
	}
	return newPrincipal("api_key", k.ID, k.Name, "", "", k.Scopes), nil
}

func ipAllowed(ip string, cidrs []string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(c); err == nil && p.Contains(addr) {
			return true
		}
	}
	return false
}

// AccessTokenTTL exposes the configured access-token lifetime.
func (s *Service) AccessTokenTTL() time.Duration { return s.iss.ttl }
