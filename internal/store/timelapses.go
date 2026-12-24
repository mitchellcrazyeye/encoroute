package store

import (
	"context"
	"encoding/json"
)

// Timelapse is a route node that saves a still from the source on an interval.
type Timelapse struct {
	ID         string          `json:"id"`
	RouteID    string          `json:"route_id"`
	Name       string          `json:"name"`
	Enabled    bool            `json:"enabled"`
	IntervalS  int             `json:"interval_s"`
	Format     string          `json:"format"`  // jpeg | png | webp
	Quality    int             `json:"quality"` // 1–100
	Width      int             `json:"width"`   // 0 = source
	StartAt    int64           `json:"start_at,omitempty"`
	EndAt      int64           `json:"end_at,omitempty"`
	DayStart   string          `json:"day_start,omitempty"` // "HH:MM"
	DayEnd     string          `json:"day_end,omitempty"`
	Timezone   string          `json:"timezone"`
	KeepDays   int             `json:"keep_days"`
	UIPosition json.RawMessage `json:"ui_position,omitempty"`
	CreatedAt  int64           `json:"created_at"`
	UpdatedAt  int64           `json:"updated_at"`
}

const tlCols = `id, route_id, name, enabled, interval_s, format, quality, width, COALESCE(start_at,0), COALESCE(end_at,0),
	COALESCE(day_start,''), COALESCE(day_end,''), timezone, keep_days, ui_position, created_at, updated_at`

func scanTimelapse(r scanner) (*Timelapse, error) {
	t := &Timelapse{}
	var ui *string
	if err := r.Scan(&t.ID, &t.RouteID, &t.Name, &t.Enabled, &t.IntervalS, &t.Format, &t.Quality, &t.Width, &t.StartAt, &t.EndAt,
		&t.DayStart, &t.DayEnd, &t.Timezone, &t.KeepDays, &ui, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	if ui != nil {
		t.UIPosition = json.RawMessage(*ui)
	}
	return t, nil
}

func (s *Store) ListTimelapses(ctx context.Context) ([]*Timelapse, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+tlCols+` FROM timelapses ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Timelapse{}
	for rows.Next() {
		t, err := scanTimelapse(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) GetTimelapse(ctx context.Context, id string) (*Timelapse, error) {
	return scanTimelapse(s.DB.QueryRowContext(ctx, `SELECT `+tlCols+` FROM timelapses WHERE id = ?`, id))
}

func nullMS(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func (s *Store) SaveTimelapse(ctx context.Context, t *Timelapse, insert bool) error {
	t.UpdatedAt = NowMS()
	if insert {
		if t.CreatedAt == 0 {
			t.CreatedAt = t.UpdatedAt
		}
		_, err := s.DB.ExecContext(ctx, `INSERT INTO timelapses (id, route_id, name, enabled, interval_s, format, quality, width,
			start_at, end_at, day_start, day_end, timezone, keep_days, ui_position, created_at, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			t.ID, t.RouteID, t.Name, b2i(t.Enabled), t.IntervalS, t.Format, t.Quality, t.Width, nullMS(t.StartAt), nullMS(t.EndAt),
			nullStr(t.DayStart), nullStr(t.DayEnd), t.Timezone, t.KeepDays, rawOrNil(t.UIPosition), t.CreatedAt, t.UpdatedAt)
		return err
	}
	return affected(s.DB.ExecContext(ctx, `UPDATE timelapses SET name=?, enabled=?, interval_s=?, format=?, quality=?, width=?,
		start_at=?, end_at=?, day_start=?, day_end=?, timezone=?, keep_days=?, ui_position=?, updated_at=? WHERE id=?`,
		t.Name, b2i(t.Enabled), t.IntervalS, t.Format, t.Quality, t.Width, nullMS(t.StartAt), nullMS(t.EndAt),
		nullStr(t.DayStart), nullStr(t.DayEnd), t.Timezone, t.KeepDays, rawOrNil(t.UIPosition), t.UpdatedAt, t.ID))
}

func (s *Store) DeleteTimelapse(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM timelapses WHERE id = ?`, id))
}

// ── frames ──────────────────────────────────────────────────────────────────

// TimelapseFrame is one saved still.
type TimelapseFrame struct {
	ID         int64  `json:"id"`
	CapturedAt int64  `json:"captured_at"`
	Path       string `json:"-"`
	Bytes      int64  `json:"bytes"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
}

func (s *Store) AddTimelapseFrame(ctx context.Context, tlID string, f *TimelapseFrame) error {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO timelapse_frames (timelapse_id, captured_at, path, bytes, width, height)
		VALUES (?,?,?,?,?,?)`, tlID, f.CapturedAt, f.Path, f.Bytes, f.Width, f.Height)
	if err != nil {
		return err
	}
	f.ID, err = res.LastInsertId()
	return err
}

// FrameStats summarises a timelapse's frames.
type FrameStats struct {
	Count   int   `json:"count"`
	Bytes   int64 `json:"bytes"`
	FirstAt int64 `json:"first_at,omitempty"`
	LastAt  int64 `json:"last_at,omitempty"`
	LastID  int64 `json:"last_id,omitempty"`
}

func (s *Store) TimelapseFrameStats(ctx context.Context, tlID string) (FrameStats, error) {
	var st FrameStats
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(bytes),0), COALESCE(MIN(captured_at),0), COALESCE(MAX(captured_at),0),
		COALESCE(MAX(id),0) FROM timelapse_frames WHERE timelapse_id = ?`, tlID).Scan(&st.Count, &st.Bytes, &st.FirstAt, &st.LastAt, &st.LastID)
	return st, err
}

// ListTimelapseFrames returns frames in [from, to] (0 = open), oldest first. With sample > 0 and more
// frames than that, it returns about sample frames spread evenly over the range (always the last).
func (s *Store) ListTimelapseFrames(ctx context.Context, tlID string, from, to int64, sample int) ([]*TimelapseFrame, error) {
	if to == 0 {
		to = 1 << 62
	}
	where := `timelapse_id = ? AND captured_at >= ? AND captured_at <= ?`
	q := `SELECT id, captured_at, path, bytes, width, height FROM timelapse_frames WHERE ` + where + ` ORDER BY captured_at, id`
	args := []any{tlID, from, to}
	if sample > 0 {
		var n int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM timelapse_frames WHERE `+where, args...).Scan(&n); err != nil {
			return nil, err
		}
		if n > sample {
			step := (n + sample - 1) / sample
			q = `SELECT id, captured_at, path, bytes, width, height FROM (
				SELECT *, ROW_NUMBER() OVER (ORDER BY captured_at, id) - 1 AS rn FROM timelapse_frames WHERE ` + where + `)
				WHERE rn % ? = 0 OR rn = ? ORDER BY captured_at, id`
			args = append(args, step, n-1)
		}
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*TimelapseFrame{}
	for rows.Next() {
		f := &TimelapseFrame{}
		if err := rows.Scan(&f.ID, &f.CapturedAt, &f.Path, &f.Bytes, &f.Width, &f.Height); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// CountTimelapseFrames counts frames in [from, to] (0 = open).
func (s *Store) CountTimelapseFrames(ctx context.Context, tlID string, from, to int64) (int, error) {
	if to == 0 {
		to = 1 << 62
	}
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM timelapse_frames WHERE timelapse_id = ? AND captured_at >= ? AND captured_at <= ?`,
		tlID, from, to).Scan(&n)
	return n, err
}

func (s *Store) GetTimelapseFrame(ctx context.Context, tlID string, id int64) (*TimelapseFrame, error) {
	f := &TimelapseFrame{}
	q := `SELECT id, captured_at, path, bytes, width, height FROM timelapse_frames WHERE timelapse_id = ? AND id = ?`
	args := []any{tlID, id}
	if id == 0 { // latest
		q = `SELECT id, captured_at, path, bytes, width, height FROM timelapse_frames WHERE timelapse_id = ? ORDER BY captured_at DESC, id DESC LIMIT 1`
		args = args[:1]
	}
	err := s.DB.QueryRowContext(ctx, q, args...).Scan(&f.ID, &f.CapturedAt, &f.Path, &f.Bytes, &f.Width, &f.Height)
	return f, notFound(err)
}

// DeleteTimelapseFramesBefore removes frame rows captured before t and returns their paths.
func (s *Store) DeleteTimelapseFramesBefore(ctx context.Context, tlID string, t int64) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `DELETE FROM timelapse_frames WHERE timelapse_id = ? AND captured_at < ? RETURNING path`, tlID, t)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}

// ── exports ─────────────────────────────────────────────────────────────────

// TimelapseExport is a video (or zip) made from a range of frames.
type TimelapseExport struct {
	ID          string          `json:"id"`
	TimelapseID string          `json:"timelapse_id"`
	Settings    json.RawMessage `json:"settings"`
	Status      string          `json:"status"`
	Progress    float64         `json:"progress"`
	Frames      int             `json:"frames"`
	DurationS   float64         `json:"duration_s"`
	LocalPath   string          `json:"-"`
	HasLocal    bool            `json:"has_local"`
	StorageID   string          `json:"storage_id,omitempty"`
	ObjectKey   string          `json:"object_key,omitempty"`
	Bytes       int64           `json:"bytes,omitempty"`
	Error       string          `json:"error,omitempty"`
	CreatedAt   int64           `json:"created_at"`
	CompletedAt int64           `json:"completed_at,omitempty"`
}

const tlxCols = `id, timelapse_id, settings, status, progress, frames, duration_s, COALESCE(local_path,''), COALESCE(storage_id,''),
	COALESCE(object_key,''), COALESCE(bytes,0), COALESCE(error,''), created_at, COALESCE(completed_at,0)`

func scanExport(r scanner) (*TimelapseExport, error) {
	x := &TimelapseExport{}
	var settings string
	if err := r.Scan(&x.ID, &x.TimelapseID, &settings, &x.Status, &x.Progress, &x.Frames, &x.DurationS, &x.LocalPath, &x.StorageID,
		&x.ObjectKey, &x.Bytes, &x.Error, &x.CreatedAt, &x.CompletedAt); err != nil {
		return nil, notFound(err)
	}
	x.Settings = json.RawMessage(settings)
	x.HasLocal = x.LocalPath != ""
	return x, nil
}

func (s *Store) CreateTimelapseExport(ctx context.Context, x *TimelapseExport) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO timelapse_exports (id, timelapse_id, settings, status, frames, duration_s, created_at)
		VALUES (?,?,?,?,?,?,?)`, x.ID, x.TimelapseID, string(x.Settings), x.Status, x.Frames, x.DurationS, x.CreatedAt)
	return err
}

func (s *Store) UpdateTimelapseExport(ctx context.Context, x *TimelapseExport) error {
	return affected(s.DB.ExecContext(ctx, `UPDATE timelapse_exports SET status=?, progress=?, frames=?, duration_s=?, local_path=?,
		storage_id=?, object_key=?, bytes=?, error=?, completed_at=? WHERE id=?`, x.Status, x.Progress, x.Frames, x.DurationS,
		nullStr(x.LocalPath), nullStr(x.StorageID), nullStr(x.ObjectKey), nullInt64(x.Bytes), nullStr(x.Error), nullInt64(x.CompletedAt), x.ID))
}

func (s *Store) GetTimelapseExport(ctx context.Context, id string) (*TimelapseExport, error) {
	return scanExport(s.DB.QueryRowContext(ctx, `SELECT `+tlxCols+` FROM timelapse_exports WHERE id = ?`, id))
}

func (s *Store) ListTimelapseExports(ctx context.Context, tlID string) ([]*TimelapseExport, error) {
	q, args := `SELECT `+tlxCols+` FROM timelapse_exports ORDER BY created_at DESC LIMIT 200`, []any{}
	if tlID != "" {
		q, args = `SELECT `+tlxCols+` FROM timelapse_exports WHERE timelapse_id = ? ORDER BY created_at DESC LIMIT 200`, []any{tlID}
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*TimelapseExport{}
	for rows.Next() {
		x, err := scanExport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) DeleteTimelapseExport(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM timelapse_exports WHERE id = ?`, id))
}

// FailUnfinishedExports marks exports interrupted by a restart.
func (s *Store) FailUnfinishedExports(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE timelapse_exports SET status='failed', error='interrupted by a restart', completed_at=?
		WHERE status IN ('pending','processing')`, NowMS())
	return err
}
