package store

import (
	"context"
	"encoding/json"
)

// RefreshToken is one link in a dashboard session's rotation chain (family).
type RefreshToken struct {
	ID        string
	UserID    string
	FamilyID  string
	TokenHash []byte
	UserAgent string
	IP        string
	ExpiresAt int64
	RotatedAt *int64
	RevokedAt *int64
	CreatedAt int64
}

func (s *Store) CreateRefreshToken(ctx context.Context, t *RefreshToken) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO refresh_tokens (id, user_id, family_id, token_hash, user_agent, ip, expires_at, created_at)
		VALUES (?,?,?,?,?,?,?,?)`, t.ID, t.UserID, t.FamilyID, t.TokenHash, t.UserAgent, t.IP, t.ExpiresAt, t.CreatedAt)
	return err
}

func (s *Store) GetRefreshTokenByHash(ctx context.Context, hash []byte) (*RefreshToken, error) {
	t := &RefreshToken{}
	err := s.DB.QueryRowContext(ctx, `SELECT id, user_id, family_id, token_hash, COALESCE(user_agent,''), COALESCE(ip,''),
		expires_at, rotated_at, revoked_at, created_at FROM refresh_tokens WHERE token_hash = ?`, hash).
		Scan(&t.ID, &t.UserID, &t.FamilyID, &t.TokenHash, &t.UserAgent, &t.IP, &t.ExpiresAt, &t.RotatedAt, &t.RevokedAt, &t.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return t, nil
}

// MarkRefreshRotated marks a token as used. It reports false if another request rotated it first.
func (s *Store) MarkRefreshRotated(ctx context.Context, id string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE refresh_tokens SET rotated_at = ? WHERE id = ? AND rotated_at IS NULL AND revoked_at IS NULL`, NowMS(), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) RevokeRefreshFamily(ctx context.Context, familyID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE refresh_tokens SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`, NowMS(), familyID)
	return err
}

func (s *Store) RevokeUserRefreshTokens(ctx context.Context, userID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE refresh_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, NowMS(), userID)
	return err
}

// RefreshFamilyActive reports whether a session still has a live (unrevoked, unexpired) token.
// Access tokens carry the family id, so logging out invalidates them immediately.
func (s *Store) RefreshFamilyActive(ctx context.Context, familyID string) (bool, error) {
	var one int
	err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM refresh_tokens WHERE family_id = ? AND revoked_at IS NULL AND expires_at > ? LIMIT 1`,
		familyID, NowMS()).Scan(&one)
	if err != nil {
		if notFound(err) == ErrNotFound {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// PruneRefreshTokens deletes tokens that expired before the given time.
func (s *Store) PruneRefreshTokens(ctx context.Context, beforeMS int64) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM refresh_tokens WHERE expires_at < ?`, beforeMS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// APIKey is a revocable programmatic credential (enc_live_... / enc_test_...).
type APIKey struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Environment  string   `json:"environment"`
	Prefix       string   `json:"prefix"`
	KeyHash      []byte   `json:"-"`
	Scopes       []string `json:"scopes"`
	AllowedCIDRs []string `json:"allowed_cidrs"`
	CreatedBy    *string  `json:"created_by"`
	ExpiresAt    *int64   `json:"expires_at"`
	LastUsedAt   *int64   `json:"last_used_at"`
	LastUsedIP   *string  `json:"last_used_ip"`
	RevokedAt    *int64   `json:"revoked_at"`
	CreatedAt    int64    `json:"created_at"`
}

const apiKeyCols = `id, name, environment, prefix, key_hash, scopes, allowed_cidrs, created_by, expires_at, last_used_at, last_used_ip, revoked_at, created_at`

func scanAPIKey(r scanner) (*APIKey, error) {
	k := &APIKey{}
	var scopes string
	var cidrs *string
	err := r.Scan(&k.ID, &k.Name, &k.Environment, &k.Prefix, &k.KeyHash, &scopes, &cidrs, &k.CreatedBy, &k.ExpiresAt,
		&k.LastUsedAt, &k.LastUsedIP, &k.RevokedAt, &k.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	if err := json.Unmarshal([]byte(scopes), &k.Scopes); err != nil {
		return nil, err
	}
	k.AllowedCIDRs = []string{}
	if cidrs != nil {
		if err := json.Unmarshal([]byte(*cidrs), &k.AllowedCIDRs); err != nil {
			return nil, err
		}
	}
	return k, nil
}

func (s *Store) CreateAPIKey(ctx context.Context, k *APIKey) error {
	scopes, _ := json.Marshal(k.Scopes)
	var cidrs any
	if len(k.AllowedCIDRs) > 0 {
		b, _ := json.Marshal(k.AllowedCIDRs)
		cidrs = string(b)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO api_keys (`+apiKeyCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		k.ID, k.Name, k.Environment, k.Prefix, k.KeyHash, string(scopes), cidrs, k.CreatedBy, k.ExpiresAt,
		k.LastUsedAt, k.LastUsedIP, k.RevokedAt, k.CreatedAt)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func (s *Store) GetAPIKey(ctx context.Context, id string) (*APIKey, error) {
	return scanAPIKey(s.DB.QueryRowContext(ctx, `SELECT `+apiKeyCols+` FROM api_keys WHERE id = ?`, id))
}

func (s *Store) GetAPIKeyByPrefix(ctx context.Context, prefix string) (*APIKey, error) {
	return scanAPIKey(s.DB.QueryRowContext(ctx, `SELECT `+apiKeyCols+` FROM api_keys WHERE prefix = ?`, prefix))
}

func (s *Store) ListAPIKeys(ctx context.Context, includeRevoked bool) ([]*APIKey, error) {
	q := `SELECT ` + apiKeyCols + ` FROM api_keys`
	if !includeRevoked {
		q += ` WHERE revoked_at IS NULL`
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*APIKey{}
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) RevokeAPIKey(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, NowMS(), id))
}

func (s *Store) TouchAPIKey(ctx context.Context, id, ip string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ?, last_used_ip = ? WHERE id = ?`, NowMS(), ip, id)
	return err
}
