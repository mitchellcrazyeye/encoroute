package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// AlertChannel is where alerts go: a webhook, Discord, Slack, Telegram or email.
type AlertChannel struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`   // webhook | discord | slack | telegram | email
	Config    json.RawMessage `json:"config"` // non-secret settings
	SecretEnc []byte          `json:"-"`      // webhook HMAC secret, bot token or SMTP password
	KeyID     string          `json:"-"`
	Enabled   bool            `json:"enabled"`
	CreatedAt int64           `json:"created_at"`
	UpdatedAt int64           `json:"updated_at"`
}

const channelCols = `id, name, kind, config, secret_enc, COALESCE(key_id,''), enabled, created_at, updated_at`

func scanChannel(r scanner) (*AlertChannel, error) {
	c := &AlertChannel{}
	var cfg string
	if err := r.Scan(&c.ID, &c.Name, &c.Kind, &cfg, &c.SecretEnc, &c.KeyID, &c.Enabled, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	c.Config = json.RawMessage(cfg)
	return c, nil
}

func (s *Store) ListAlertChannels(ctx context.Context) ([]*AlertChannel, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+channelCols+` FROM alert_channels ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*AlertChannel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) GetAlertChannel(ctx context.Context, id string) (*AlertChannel, error) {
	return scanChannel(s.DB.QueryRowContext(ctx, `SELECT `+channelCols+` FROM alert_channels WHERE id = ?`, id))
}

func (s *Store) SaveAlertChannel(ctx context.Context, c *AlertChannel, insert bool) error {
	now := NowMS()
	c.UpdatedAt = now
	cfg := string(c.Config)
	if cfg == "" {
		cfg = "{}"
	}
	if insert {
		c.CreatedAt = now
		_, err := s.DB.ExecContext(ctx, `INSERT INTO alert_channels (id, name, kind, config, secret_enc, key_id, enabled, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?)`,
			c.ID, c.Name, c.Kind, cfg, c.SecretEnc, nullStr(c.KeyID), b2i(c.Enabled), c.CreatedAt, c.UpdatedAt)
		return err
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE alert_channels SET name=?, config=?, secret_enc=?, key_id=?, enabled=?, updated_at=? WHERE id=?`,
		c.Name, cfg, c.SecretEnc, nullStr(c.KeyID), b2i(c.Enabled), c.UpdatedAt, c.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteAlertChannel(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM alert_channels WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AlertRule matches events and sends them to channels.
type AlertRule struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	EventTypes []string        `json:"event_types"` // exact, "stream.*" or "*"
	Filter     json.RawMessage `json:"filter,omitempty"`
	Params     json.RawMessage `json:"params,omitempty"`
	CooldownS  int             `json:"cooldown_s"`
	Enabled    bool            `json:"enabled"`
	ChannelIDs []string        `json:"channel_ids"`
	CreatedAt  int64           `json:"created_at"`
	UpdatedAt  int64           `json:"updated_at"`
}

func (s *Store) ListAlertRules(ctx context.Context) ([]*AlertRule, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, event_types, filter, params, cooldown_s, enabled, created_at, updated_at
		FROM alert_rules ORDER BY name`)
	if err != nil {
		return nil, err
	}
	out := []*AlertRule{}
	byID := map[string]*AlertRule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
		byID[r.ID] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	links, err := s.DB.QueryContext(ctx, `SELECT rule_id, channel_id FROM alert_rule_channels`)
	if err != nil {
		return nil, err
	}
	defer links.Close()
	for links.Next() {
		var rid, cid string
		if err := links.Scan(&rid, &cid); err != nil {
			return nil, err
		}
		if r := byID[rid]; r != nil {
			r.ChannelIDs = append(r.ChannelIDs, cid)
		}
	}
	return out, links.Err()
}

func scanRule(r scanner) (*AlertRule, error) {
	a := &AlertRule{ChannelIDs: []string{}}
	var types string
	var filter, params sql.NullString
	if err := r.Scan(&a.ID, &a.Name, &types, &filter, &params, &a.CooldownS, &a.Enabled, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	_ = json.Unmarshal([]byte(types), &a.EventTypes)
	if filter.Valid {
		a.Filter = json.RawMessage(filter.String)
	}
	if params.Valid {
		a.Params = json.RawMessage(params.String)
	}
	return a, nil
}

func (s *Store) GetAlertRule(ctx context.Context, id string) (*AlertRule, error) {
	a, err := scanRule(s.DB.QueryRowContext(ctx, `SELECT id, name, event_types, filter, params, cooldown_s, enabled, created_at, updated_at
		FROM alert_rules WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT channel_id FROM alert_rule_channels WHERE rule_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, err
		}
		a.ChannelIDs = append(a.ChannelIDs, cid)
	}
	return a, rows.Err()
}

func rawOrNull(m json.RawMessage) any {
	if len(m) == 0 || string(m) == "null" {
		return nil
	}
	return string(m)
}

// SaveAlertRule inserts or updates a rule and replaces its channel links.
func (s *Store) SaveAlertRule(ctx context.Context, a *AlertRule, insert bool) error {
	now := NowMS()
	a.UpdatedAt = now
	types, _ := json.Marshal(a.EventTypes)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if insert {
		a.CreatedAt = now
		_, err = tx.ExecContext(ctx, `INSERT INTO alert_rules (id, name, event_types, filter, params, cooldown_s, enabled, created_at, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?)`, a.ID, a.Name, string(types), rawOrNull(a.Filter), rawOrNull(a.Params), a.CooldownS, b2i(a.Enabled), a.CreatedAt, a.UpdatedAt)
	} else {
		var res sql.Result
		res, err = tx.ExecContext(ctx, `UPDATE alert_rules SET name=?, event_types=?, filter=?, params=?, cooldown_s=?, enabled=?, updated_at=? WHERE id=?`,
			a.Name, string(types), rawOrNull(a.Filter), rawOrNull(a.Params), a.CooldownS, b2i(a.Enabled), a.UpdatedAt, a.ID)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				return ErrNotFound
			}
		}
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM alert_rule_channels WHERE rule_id = ?`, a.ID); err != nil {
		return err
	}
	for _, cid := range a.ChannelIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO alert_rule_channels (rule_id, channel_id) VALUES (?,?)`, a.ID, cid); err != nil {
			if isForeignKey(err) {
				return ErrNotFound
			}
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DeleteAlertRule(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM alert_rules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Delivery is one attempt-tracked send of an event to a channel (the outbox).
type Delivery struct {
	ID            string `json:"id"`
	EventID       string `json:"event_id"`
	EventType     string `json:"event_type,omitempty"`
	RuleID        string `json:"rule_id,omitempty"`
	ChannelID     string `json:"channel_id"`
	ChannelName   string `json:"channel_name,omitempty"`
	Status        string `json:"status"` // pending | sent | failed | dead
	Attempts      int    `json:"attempts"`
	NextAttemptAt int64  `json:"next_attempt_at"`
	ResponseCode  int    `json:"response_code,omitempty"`
	Error         string `json:"error,omitempty"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
}

func (s *Store) InsertDelivery(ctx context.Context, d *Delivery) error {
	now := NowMS()
	d.CreatedAt, d.UpdatedAt = now, now
	_, err := s.DB.ExecContext(ctx, `INSERT INTO event_deliveries (id, event_id, rule_id, channel_id, status, attempts, next_attempt_at, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?)`, d.ID, d.EventID, nullStr(d.RuleID), d.ChannelID, d.Status, d.Attempts, d.NextAttemptAt, d.CreatedAt, d.UpdatedAt)
	return err
}

func (s *Store) UpdateDelivery(ctx context.Context, d *Delivery) error {
	d.UpdatedAt = NowMS()
	_, err := s.DB.ExecContext(ctx, `UPDATE event_deliveries SET status=?, attempts=?, next_attempt_at=?, response_code=?, error=?, updated_at=? WHERE id=?`,
		d.Status, d.Attempts, d.NextAttemptAt, d.ResponseCode, nullStr(d.Error), d.UpdatedAt, d.ID)
	return err
}

const deliveryQuery = `SELECT d.id, d.event_id, COALESCE(e.type,''), COALESCE(d.rule_id,''), d.channel_id, COALESCE(c.name,''), d.status,
	d.attempts, d.next_attempt_at, COALESCE(d.response_code,0), COALESCE(d.error,''), d.created_at, d.updated_at
	FROM event_deliveries d LEFT JOIN events e ON e.id = d.event_id LEFT JOIN alert_channels c ON c.id = d.channel_id`

func scanDelivery(r scanner) (*Delivery, error) {
	d := &Delivery{}
	err := r.Scan(&d.ID, &d.EventID, &d.EventType, &d.RuleID, &d.ChannelID, &d.ChannelName, &d.Status, &d.Attempts,
		&d.NextAttemptAt, &d.ResponseCode, &d.Error, &d.CreatedAt, &d.UpdatedAt)
	return d, notFound(err)
}

func (s *Store) GetDelivery(ctx context.Context, id string) (*Delivery, error) {
	return scanDelivery(s.DB.QueryRowContext(ctx, deliveryQuery+` WHERE d.id = ?`, id))
}

// ListDeliveries lists deliveries newest first, optionally by status.
func (s *Store) ListDeliveries(ctx context.Context, status string, p Page) ([]*Delivery, error) {
	q, args := deliveryQuery+` WHERE 1=1`, []any{}
	if status != "" {
		q += ` AND d.status = ?`
		args = append(args, status)
	}
	if p.Cursor != "" {
		q += ` AND d.id < ?`
		args = append(args, p.Cursor)
	}
	q += ` ORDER BY d.id DESC LIMIT ?`
	args = append(args, p.limit())
	return s.queryDeliveries(ctx, q, args...)
}

// DueDeliveries returns pending or failed deliveries whose next attempt is due.
func (s *Store) DueDeliveries(ctx context.Context, now int64, limit int) ([]*Delivery, error) {
	return s.queryDeliveries(ctx, deliveryQuery+` WHERE d.status IN ('pending','failed') AND d.next_attempt_at <= ? ORDER BY d.next_attempt_at LIMIT ?`, now, limit)
}

func (s *Store) queryDeliveries(ctx context.Context, q string, args ...any) ([]*Delivery, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Delivery{}
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetEvent returns one stored event.
func (s *Store) GetEvent(ctx context.Context, id string) (*Event, error) {
	e := &Event{}
	var payload string
	err := s.DB.QueryRowContext(ctx, `SELECT id, type, severity, COALESCE(entity_type,''), COALESCE(entity_id,''), payload, created_at
		FROM events WHERE id = ?`, id).Scan(&e.ID, &e.Type, &e.Severity, &e.EntityType, &e.EntityID, &payload, &e.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	e.Payload = json.RawMessage(payload)
	return e, nil
}
