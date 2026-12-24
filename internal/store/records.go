package store

import (
	"context"
	"encoding/json"
)

// AuditEntry records one change made through the API.
type AuditEntry struct {
	ID         string          `json:"id"`
	ActorType  string          `json:"actor_type"` // user | api_key | system
	ActorID    string          `json:"actor_id,omitempty"`
	Action     string          `json:"action"`
	EntityType string          `json:"entity_type"`
	EntityID   string          `json:"entity_id,omitempty"`
	IP         string          `json:"ip,omitempty"`
	Diff       json.RawMessage `json:"diff,omitempty"`
	CreatedAt  int64           `json:"created_at"`
}

func (s *Store) InsertAudit(ctx context.Context, a *AuditEntry) error {
	var diff any
	if len(a.Diff) > 0 {
		diff = string(a.Diff)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO audit_log (id, actor_type, actor_id, action, entity_type, entity_id, ip, diff, created_at)
		VALUES (?,?,?,?,?,?,?,?,?)`, a.ID, a.ActorType, nullStr(a.ActorID), a.Action, a.EntityType, nullStr(a.EntityID), nullStr(a.IP), diff, a.CreatedAt)
	return err
}

func (s *Store) ListAudit(ctx context.Context, p Page) ([]*AuditEntry, error) {
	q := `SELECT id, actor_type, COALESCE(actor_id,''), action, entity_type, COALESCE(entity_id,''), COALESCE(ip,''), diff, created_at FROM audit_log`
	args := []any{}
	if p.Cursor != "" {
		q += ` WHERE id < ?`
		args = append(args, p.Cursor)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, p.limit())
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*AuditEntry{}
	for rows.Next() {
		a := &AuditEntry{}
		var diff *string
		if err := rows.Scan(&a.ID, &a.ActorType, &a.ActorID, &a.Action, &a.EntityType, &a.EntityID, &a.IP, &diff, &a.CreatedAt); err != nil {
			return nil, err
		}
		if diff != nil {
			a.Diff = json.RawMessage(*diff)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Event is a persisted system event (stream.started, destination.failed, ...).
type Event struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	Severity   string          `json:"severity"`
	EntityType string          `json:"entity_type,omitempty"`
	EntityID   string          `json:"entity_id,omitempty"`
	Payload    json.RawMessage `json:"payload"`
	CreatedAt  int64           `json:"created_at"`
}

func (s *Store) InsertEvent(ctx context.Context, e *Event) error {
	payload := string(e.Payload)
	if payload == "" {
		payload = "{}"
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO events (id, type, severity, entity_type, entity_id, payload, created_at) VALUES (?,?,?,?,?,?,?)`,
		e.ID, e.Type, e.Severity, nullStr(e.EntityType), nullStr(e.EntityID), payload, e.CreatedAt)
	return err
}

// ListEvents lists events newest first, optionally filtered by exact type.
func (s *Store) ListEvents(ctx context.Context, eventType string, p Page) ([]*Event, error) {
	q := `SELECT id, type, severity, COALESCE(entity_type,''), COALESCE(entity_id,''), payload, created_at FROM events WHERE 1=1`
	args := []any{}
	if eventType != "" {
		q += ` AND type = ?`
		args = append(args, eventType)
	}
	if p.Cursor != "" {
		q += ` AND id < ?`
		args = append(args, p.Cursor)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, p.limit())
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Event{}
	for rows.Next() {
		e := &Event{}
		var payload string
		if err := rows.Scan(&e.ID, &e.Type, &e.Severity, &e.EntityType, &e.EntityID, &payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Payload = json.RawMessage(payload)
		out = append(out, e)
	}
	return out, rows.Err()
}

// StorageTarget is a destination for recordings and clips: local disk or S3-compatible.
type StorageTarget struct {
	ID             string
	Name           string
	Kind           string // local | s3
	Endpoint       string
	Region         string
	Bucket         string
	PathPrefix     string
	ForcePathStyle bool
	AccessKeyEnc   []byte
	SecretKeyEnc   []byte
	KeyID          string
	PublicBaseURL  string
	IsDefault      bool
	CreatedAt      int64
	UpdatedAt      int64
}

const storageCols = `id, name, kind, COALESCE(endpoint,''), COALESCE(region,''), COALESCE(bucket,''), path_prefix, force_path_style,
	access_key_enc, secret_key_enc, COALESCE(key_id,''), COALESCE(public_base_url,''), is_default, created_at, updated_at`

func scanStorage(r scanner) (*StorageTarget, error) {
	t := &StorageTarget{}
	err := r.Scan(&t.ID, &t.Name, &t.Kind, &t.Endpoint, &t.Region, &t.Bucket, &t.PathPrefix, &t.ForcePathStyle,
		&t.AccessKeyEnc, &t.SecretKeyEnc, &t.KeyID, &t.PublicBaseURL, &t.IsDefault, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return t, nil
}

func (s *Store) ListStorageTargets(ctx context.Context) ([]*StorageTarget, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+storageCols+` FROM storage_targets ORDER BY is_default DESC, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*StorageTarget{}
	for rows.Next() {
		t, err := scanStorage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) GetStorageTarget(ctx context.Context, id string) (*StorageTarget, error) {
	return scanStorage(s.DB.QueryRowContext(ctx, `SELECT `+storageCols+` FROM storage_targets WHERE id = ?`, id))
}

// SaveStorageTarget inserts or updates a target. Marking it default clears the flag on all others.
func (s *Store) SaveStorageTarget(ctx context.Context, t *StorageTarget, insert bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t.UpdatedAt = NowMS()
	if insert {
		if t.CreatedAt == 0 {
			t.CreatedAt = t.UpdatedAt
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO storage_targets (id, name, kind, endpoint, region, bucket, path_prefix, force_path_style,
			access_key_enc, secret_key_enc, key_id, public_base_url, is_default, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			t.ID, t.Name, t.Kind, nullStr(t.Endpoint), nullStr(t.Region), nullStr(t.Bucket), t.PathPrefix, b2i(t.ForcePathStyle),
			t.AccessKeyEnc, t.SecretKeyEnc, nullStr(t.KeyID), nullStr(t.PublicBaseURL), b2i(t.IsDefault), t.CreatedAt, t.UpdatedAt)
	} else {
		err = affected(tx.ExecContext(ctx, `UPDATE storage_targets SET name=?, kind=?, endpoint=?, region=?, bucket=?, path_prefix=?, force_path_style=?,
			access_key_enc=?, secret_key_enc=?, key_id=?, public_base_url=?, is_default=?, updated_at=? WHERE id=?`,
			t.Name, t.Kind, nullStr(t.Endpoint), nullStr(t.Region), nullStr(t.Bucket), t.PathPrefix, b2i(t.ForcePathStyle),
			t.AccessKeyEnc, t.SecretKeyEnc, nullStr(t.KeyID), nullStr(t.PublicBaseURL), b2i(t.IsDefault), t.UpdatedAt, t.ID))
	}
	if err != nil {
		return err
	}
	if t.IsDefault {
		if _, err := tx.ExecContext(ctx, `UPDATE storage_targets SET is_default = 0 WHERE id <> ?`, t.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DeleteStorageTarget(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM storage_targets WHERE id = ?`, id))
}
