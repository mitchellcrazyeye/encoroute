package store

import "context"

// ClipDesk is a shareable link to an input's clip desk: watch the live DVR window and cut clips,
// without an account.
type ClipDesk struct {
	ID           string `json:"id"`
	InputID      string `json:"input_id"`
	Name         string `json:"name"`
	KeyHash      string `json:"-"`
	KeyEnc       []byte `json:"-"`
	AllowArchive bool   `json:"allow_archive"`
	AllowPrecise bool   `json:"allow_precise"`
	MaxClipS     int    `json:"max_clip_s"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	CreatedBy    string `json:"created_by,omitempty"`
	CreatedAt    int64  `json:"created_at"`
	LastUsedAt   int64  `json:"last_used_at,omitempty"`
}

const deskCols = `id, input_id, name, key_hash, key_enc, allow_archive, allow_precise, max_clip_s, expires_at,
	COALESCE(created_by,''), created_at, last_used_at`

func scanDesk(r scanner) (*ClipDesk, error) {
	d := &ClipDesk{}
	if err := r.Scan(&d.ID, &d.InputID, &d.Name, &d.KeyHash, &d.KeyEnc, &d.AllowArchive, &d.AllowPrecise, &d.MaxClipS,
		&d.ExpiresAt, &d.CreatedBy, &d.CreatedAt, &d.LastUsedAt); err != nil {
		return nil, notFound(err)
	}
	return d, nil
}

func (s *Store) CreateDesk(ctx context.Context, d *ClipDesk) error {
	if d.CreatedAt == 0 {
		d.CreatedAt = NowMS()
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO clip_desks (id, input_id, name, key_hash, key_enc, allow_archive, allow_precise, max_clip_s,
		expires_at, created_by, created_at, last_used_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, d.ID, d.InputID, d.Name,
		d.KeyHash, d.KeyEnc, b2i(d.AllowArchive), b2i(d.AllowPrecise), d.MaxClipS, d.ExpiresAt, nullStr(d.CreatedBy), d.CreatedAt, d.LastUsedAt)
	if isForeignKey(err) {
		return ErrNotFound
	}
	return err
}

func (s *Store) GetDesk(ctx context.Context, id string) (*ClipDesk, error) {
	return scanDesk(s.DB.QueryRowContext(ctx, `SELECT `+deskCols+` FROM clip_desks WHERE id = ?`, id))
}

func (s *Store) DeskByKeyHash(ctx context.Context, hash string) (*ClipDesk, error) {
	return scanDesk(s.DB.QueryRowContext(ctx, `SELECT `+deskCols+` FROM clip_desks WHERE key_hash = ?`, hash))
}

func (s *Store) ListDesks(ctx context.Context, inputID string) ([]*ClipDesk, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+deskCols+` FROM clip_desks WHERE input_id = ? ORDER BY created_at DESC`, inputID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*ClipDesk{}
	for rows.Next() {
		d, err := scanDesk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) TouchDesk(ctx context.Context, id string) {
	_, _ = s.DB.ExecContext(ctx, `UPDATE clip_desks SET last_used_at = ? WHERE id = ?`, NowMS(), id)
}

func (s *Store) DeleteDesk(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM clip_desks WHERE id = ?`, id))
}
