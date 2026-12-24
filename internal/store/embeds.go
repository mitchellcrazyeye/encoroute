package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// EmbedPlayer is a branded, embeddable player for a pull output.
type EmbedPlayer struct {
	ID             string          `json:"id"`
	OutputID       string          `json:"output_id"`
	Name           string          `json:"name"`
	Tech           string          `json:"tech"` // auto | whep | llhls | hls
	Branding       json.RawMessage `json:"branding,omitempty"`
	AllowedOrigins []string        `json:"allowed_origins"`
	RequireToken   bool            `json:"require_token"`
	Autoplay       bool            `json:"autoplay"`
	Muted          bool            `json:"muted"`
	CreatedAt      int64           `json:"created_at"`
	UpdatedAt      int64           `json:"updated_at"`
}

const embedCols = `id, output_id, name, tech, branding, allowed_origins, require_token, autoplay, muted, created_at, updated_at`

func scanEmbed(r scanner) (*EmbedPlayer, error) {
	e := &EmbedPlayer{AllowedOrigins: []string{}}
	var branding, origins sql.NullString
	if err := r.Scan(&e.ID, &e.OutputID, &e.Name, &e.Tech, &branding, &origins, &e.RequireToken, &e.Autoplay, &e.Muted,
		&e.CreatedAt, &e.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	if branding.Valid {
		e.Branding = json.RawMessage(branding.String)
	}
	if origins.Valid {
		_ = json.Unmarshal([]byte(origins.String), &e.AllowedOrigins)
	}
	return e, nil
}

func (s *Store) ListEmbeds(ctx context.Context) ([]*EmbedPlayer, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+embedCols+` FROM embed_players ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*EmbedPlayer{}
	for rows.Next() {
		e, err := scanEmbed(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) GetEmbed(ctx context.Context, id string) (*EmbedPlayer, error) {
	return scanEmbed(s.DB.QueryRowContext(ctx, `SELECT `+embedCols+` FROM embed_players WHERE id = ?`, id))
}

func (s *Store) SaveEmbed(ctx context.Context, e *EmbedPlayer, insert bool) error {
	now := NowMS()
	e.UpdatedAt = now
	var origins any
	if len(e.AllowedOrigins) > 0 {
		b, _ := json.Marshal(e.AllowedOrigins)
		origins = string(b)
	}
	if insert {
		e.CreatedAt = now
		_, err := s.DB.ExecContext(ctx, `INSERT INTO embed_players (`+embedCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			e.ID, e.OutputID, e.Name, e.Tech, rawOrNull(e.Branding), origins, b2i(e.RequireToken), b2i(e.Autoplay), b2i(e.Muted), e.CreatedAt, e.UpdatedAt)
		if isForeignKey(err) {
			return ErrNotFound
		}
		return err
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE embed_players SET name=?, tech=?, branding=?, allowed_origins=?, require_token=?, autoplay=?, muted=?, updated_at=? WHERE id=?`,
		e.Name, e.Tech, rawOrNull(e.Branding), origins, b2i(e.RequireToken), b2i(e.Autoplay), b2i(e.Muted), e.UpdatedAt, e.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteEmbed(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM embed_players WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
