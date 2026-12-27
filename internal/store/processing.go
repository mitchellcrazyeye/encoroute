package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// ── transcode profiles ──────────────────────────────────────────────────────

// Rendition is one output of a transcode profile (one rung of an ABR ladder).
type Rendition struct {
	ID          string  `json:"id"`
	Position    int     `json:"position"`
	Name        string  `json:"name"`
	VideoCodec  string  `json:"video_codec"` // copy | h264 | h265
	Width       int     `json:"width,omitempty"`
	Height      int     `json:"height,omitempty"`
	ScaleMode   string  `json:"scale_mode"`
	FPS         string  `json:"fps,omitempty"`
	FPSMode     string  `json:"fps_mode"`
	RateControl string  `json:"rate_control"`
	Bitrate     int     `json:"bitrate,omitempty"`
	MaxBitrate  int     `json:"max_bitrate,omitempty"`
	GOPSeconds  float64 `json:"gop_seconds"`
	BFrames     int     `json:"b_frames"`
	Preset      string  `json:"preset,omitempty"`
	H264Profile string  `json:"h264_profile,omitempty"`
}

// Profile is a transcode profile: audio settings plus one or more video renditions.
type Profile struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	HWAccel      string          `json:"hw_accel"`
	AudioCodec   string          `json:"audio_codec,omitempty"` // copy | aac | opus
	AudioBitrate int             `json:"audio_bitrate,omitempty"`
	AudioRate    int             `json:"audio_rate,omitempty"`
	Loudnorm     bool            `json:"loudnorm"`
	Extra        json.RawMessage `json:"extra,omitempty"`
	IsBuiltin    bool            `json:"is_builtin"`
	Renditions   []*Rendition    `json:"renditions"`
	CreatedAt    int64           `json:"created_at"`
	UpdatedAt    int64           `json:"updated_at"`
}

func (s *Store) loadRenditions(ctx context.Context, p *Profile) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, position, name, video_codec, COALESCE(width,0), COALESCE(height,0), scale_mode,
		COALESCE(fps,''), fps_mode, rate_control, COALESCE(bitrate,0), COALESCE(max_bitrate,0), gop_seconds, b_frames,
		COALESCE(preset,''), COALESCE(h264_profile,'') FROM profile_renditions WHERE profile_id = ? ORDER BY position`, p.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	p.Renditions = []*Rendition{}
	for rows.Next() {
		r := &Rendition{}
		if err := rows.Scan(&r.ID, &r.Position, &r.Name, &r.VideoCodec, &r.Width, &r.Height, &r.ScaleMode, &r.FPS, &r.FPSMode,
			&r.RateControl, &r.Bitrate, &r.MaxBitrate, &r.GOPSeconds, &r.BFrames, &r.Preset, &r.H264Profile); err != nil {
			return err
		}
		p.Renditions = append(p.Renditions, r)
	}
	return rows.Err()
}

const profileCols = `id, name, hw_accel, COALESCE(audio_codec,''), COALESCE(audio_bitrate,0), COALESCE(audio_rate,0), loudnorm,
	extra, is_builtin, created_at, updated_at`

func scanProfile(r scanner) (*Profile, error) {
	p := &Profile{}
	var extra *string
	if err := r.Scan(&p.ID, &p.Name, &p.HWAccel, &p.AudioCodec, &p.AudioBitrate, &p.AudioRate, &p.Loudnorm, &extra,
		&p.IsBuiltin, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	if extra != nil {
		p.Extra = json.RawMessage(*extra)
	}
	return p, nil
}

func (s *Store) GetProfile(ctx context.Context, id string) (*Profile, error) {
	p, err := scanProfile(s.DB.QueryRowContext(ctx, `SELECT `+profileCols+` FROM transcode_profiles WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return p, s.loadRenditions(ctx, p)
}

func (s *Store) ListProfiles(ctx context.Context) ([]*Profile, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+profileCols+` FROM transcode_profiles ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var out []*Profile
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	rows.Close()
	for _, p := range out {
		if err := s.loadRenditions(ctx, p); err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = []*Profile{}
	}
	return out, nil
}

// SaveProfile writes a profile and replaces its renditions in one transaction.
func (s *Store) SaveProfile(ctx context.Context, p *Profile, insert bool) error {
	p.UpdatedAt = NowMS()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if insert {
		if p.CreatedAt == 0 {
			p.CreatedAt = p.UpdatedAt
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO transcode_profiles (id, name, hw_accel, audio_codec, audio_bitrate, audio_rate,
			loudnorm, extra, is_builtin, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`, p.ID, p.Name, p.HWAccel,
			nullStr(p.AudioCodec), nullInt(p.AudioBitrate), nullInt(p.AudioRate), b2i(p.Loudnorm), rawOrNil(p.Extra),
			b2i(p.IsBuiltin), p.CreatedAt, p.UpdatedAt)
	} else {
		err = affected(tx.ExecContext(ctx, `UPDATE transcode_profiles SET name=?, hw_accel=?, audio_codec=?, audio_bitrate=?,
			audio_rate=?, loudnorm=?, extra=?, updated_at=? WHERE id=?`, p.Name, p.HWAccel, nullStr(p.AudioCodec),
			nullInt(p.AudioBitrate), nullInt(p.AudioRate), b2i(p.Loudnorm), rawOrNil(p.Extra), p.UpdatedAt, p.ID))
	}
	if isUnique(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM profile_renditions WHERE profile_id = ?`, p.ID); err != nil {
		return err
	}
	for i, r := range p.Renditions {
		r.Position = i
		if _, err := tx.ExecContext(ctx, `INSERT INTO profile_renditions (id, profile_id, position, name, video_codec, width, height,
			scale_mode, fps, fps_mode, rate_control, bitrate, max_bitrate, gop_seconds, b_frames, preset, h264_profile)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, r.ID, p.ID, r.Position, r.Name, r.VideoCodec, nullInt(r.Width),
			nullInt(r.Height), r.ScaleMode, nullStr(r.FPS), r.FPSMode, r.RateControl, nullInt(r.Bitrate), nullInt(r.MaxBitrate),
			r.GOPSeconds, r.BFrames, nullStr(r.Preset), nullStr(r.H264Profile)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteProfile fails with ErrConflict while a route uses the profile.
func (s *Store) DeleteProfile(ctx context.Context, id string) error {
	err := affected(s.DB.ExecContext(ctx, `DELETE FROM transcode_profiles WHERE id = ?`, id))
	if err != nil && isForeignKey(err) {
		return ErrConflict
	}
	return err
}

// ── slates ──────────────────────────────────────────────────────────────────

type Slate struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	SourcePath string `json:"-"`
	Kind       string `json:"kind"`  // video | image
	Audio      string `json:"audio"` // silence | tone
	DurationMS int    `json:"duration_ms,omitempty"`
	IsBuiltin  bool   `json:"is_builtin"`
	CreatedAt  int64  `json:"created_at"`
}

const slateCols = `id, name, source_path, kind, audio, COALESCE(duration_ms,0), is_builtin, created_at`

func scanSlate(r scanner) (*Slate, error) {
	sl := &Slate{}
	if err := r.Scan(&sl.ID, &sl.Name, &sl.SourcePath, &sl.Kind, &sl.Audio, &sl.DurationMS, &sl.IsBuiltin, &sl.CreatedAt); err != nil {
		return nil, notFound(err)
	}
	return sl, nil
}

func (s *Store) CreateSlate(ctx context.Context, sl *Slate) error {
	if sl.CreatedAt == 0 {
		sl.CreatedAt = NowMS()
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO slates (id, name, source_path, kind, audio, duration_ms, is_builtin, created_at)
		VALUES (?,?,?,?,?,?,?,?)`, sl.ID, sl.Name, sl.SourcePath, sl.Kind, sl.Audio, nullInt(sl.DurationMS), b2i(sl.IsBuiltin), sl.CreatedAt)
	return err
}

func (s *Store) GetSlate(ctx context.Context, id string) (*Slate, error) {
	return scanSlate(s.DB.QueryRowContext(ctx, `SELECT `+slateCols+` FROM slates WHERE id = ?`, id))
}

func (s *Store) BuiltinSlate(ctx context.Context) (*Slate, error) {
	return scanSlate(s.DB.QueryRowContext(ctx, `SELECT `+slateCols+` FROM slates WHERE is_builtin = 1 ORDER BY created_at LIMIT 1`))
}

func (s *Store) ListSlates(ctx context.Context) ([]*Slate, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+slateCols+` FROM slates ORDER BY is_builtin DESC, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Slate{}
	for rows.Next() {
		sl, err := scanSlate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSlate(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM slates WHERE id = ? AND is_builtin = 0`, id))
}

// ── recordings ──────────────────────────────────────────────────────────────

type Recording struct {
	ID         string           `json:"id"`
	InputID    string           `json:"input_id,omitempty"`
	Trigger    string           `json:"trigger"` // continuous | manual | api
	Status     string           `json:"status"`  // recording | finalizing | complete | failed
	Format     string           `json:"format"`
	StartedAt  int64            `json:"started_at"`
	EndedAt    int64            `json:"ended_at,omitempty"`
	DurationMS int64            `json:"duration_ms,omitempty"`
	Bytes      int64            `json:"bytes"`
	Error      string           `json:"error,omitempty"`
	Files      []*RecordingFile `json:"files,omitempty"`
}

type RecordingFile struct {
	ID         string `json:"id"`
	Seq        int    `json:"seq"`
	LocalPath  string `json:"-"`
	HasLocal   bool   `json:"has_local"`
	StorageID  string `json:"storage_id,omitempty"`
	ObjectKey  string `json:"object_key,omitempty"`
	StartAt    int64  `json:"start_at"`
	DurationMS int64  `json:"duration_ms"`
	Bytes      int64  `json:"bytes"`
}

const recCols = `id, COALESCE(input_id,''), trigger, status, format, started_at, COALESCE(ended_at,0), COALESCE(duration_ms,0), bytes, COALESCE(error,'')`

func scanRec(r scanner) (*Recording, error) {
	x := &Recording{}
	if err := r.Scan(&x.ID, &x.InputID, &x.Trigger, &x.Status, &x.Format, &x.StartedAt, &x.EndedAt, &x.DurationMS, &x.Bytes, &x.Error); err != nil {
		return nil, notFound(err)
	}
	return x, nil
}

func (s *Store) CreateRecording(ctx context.Context, x *Recording) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO recordings (id, input_id, trigger, status, format, started_at, bytes) VALUES (?,?,?,?,?,?,0)`,
		x.ID, nullStr(x.InputID), x.Trigger, x.Status, x.Format, x.StartedAt)
	return err
}

func (s *Store) UpdateRecording(ctx context.Context, x *Recording) error {
	return affected(s.DB.ExecContext(ctx, `UPDATE recordings SET status=?, ended_at=?, duration_ms=?, bytes=?, error=? WHERE id=?`,
		x.Status, nullInt64(x.EndedAt), nullInt64(x.DurationMS), x.Bytes, nullStr(x.Error), x.ID))
}

func (s *Store) GetRecording(ctx context.Context, id string) (*Recording, error) {
	x, err := scanRec(s.DB.QueryRowContext(ctx, `SELECT `+recCols+` FROM recordings WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, seq, COALESCE(local_path,''), COALESCE(storage_id,''), COALESCE(object_key,''),
		start_at, duration_ms, bytes FROM recording_files WHERE recording_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		f := &RecordingFile{}
		if err := rows.Scan(&f.ID, &f.Seq, &f.LocalPath, &f.StorageID, &f.ObjectKey, &f.StartAt, &f.DurationMS, &f.Bytes); err != nil {
			return nil, err
		}
		f.HasLocal = f.LocalPath != ""
		x.Files = append(x.Files, f)
	}
	return x, rows.Err()
}

// ListRecordings lists recordings, newest first, optionally for one input.
func (s *Store) ListRecordings(ctx context.Context, inputID string, limit int) ([]*Recording, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q, args := `SELECT `+recCols+` FROM recordings`, []any{}
	if inputID != "" {
		q += ` WHERE input_id = ?`
		args = append(args, inputID)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY started_at DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Recording{}
	for rows.Next() {
		x, err := scanRec(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) DeleteRecording(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM recordings WHERE id = ?`, id))
}

// FailUnfinishedRecordings marks recordings left open by a crash or restart.
func (s *Store) FailUnfinishedRecordings(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE recordings SET status='failed', error='interrupted by restart', ended_at=?
		WHERE status IN ('recording','finalizing')`, NowMS())
	return err
}

func (s *Store) AddRecordingFile(ctx context.Context, recID string, f *RecordingFile) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO recording_files (id, recording_id, seq, local_path, start_at, duration_ms, bytes)
		VALUES (?,?,?,?,?,?,?)`, f.ID, recID, f.Seq, nullStr(f.LocalPath), f.StartAt, f.DurationMS, f.Bytes)
	return err
}

func (s *Store) SetRecordingFileRemote(ctx context.Context, fileID, storageID, key string, dropLocal bool) error {
	q := `UPDATE recording_files SET storage_id=?, object_key=? WHERE id=?`
	if dropLocal {
		q = `UPDATE recording_files SET storage_id=?, object_key=?, local_path=NULL WHERE id=?`
	}
	_, err := s.DB.ExecContext(ctx, q, storageID, key, fileID)
	return err
}

// ── clips ───────────────────────────────────────────────────────────────────

type Clip struct {
	ID           string `json:"id"`
	InputID      string `json:"input_id,omitempty"`
	RequestedBy  string `json:"requested_by,omitempty"`
	Seconds      int    `json:"seconds"`
	EndOffsetS   int    `json:"end_offset"`
	Precise      bool   `json:"precise"`
	Destination  string `json:"destination"`
	Status       string `json:"status"`
	RangeStartAt int64  `json:"range_start_at,omitempty"`
	RangeEndAt   int64  `json:"range_end_at,omitempty"`
	LocalPath    string `json:"-"`
	HasLocal     bool   `json:"has_local"`
	StorageID    string `json:"storage_id,omitempty"`
	ObjectKey    string `json:"object_key,omitempty"`
	Bytes        int64  `json:"bytes,omitempty"`
	Error        string `json:"error,omitempty"`
	CreatedAt    int64  `json:"created_at"`
	CompletedAt  int64  `json:"completed_at,omitempty"`
	Title        string `json:"title,omitempty"`
	DeskID       string `json:"desk_id,omitempty"` // made through a clip desk link
}

const clipCols = `id, COALESCE(input_id,''), COALESCE(requested_by,''), seconds, end_offset_s, precise, destination, status,
	COALESCE(range_start_at,0), COALESCE(range_end_at,0), COALESCE(local_path,''), COALESCE(storage_id,''), COALESCE(object_key,''),
	COALESCE(bytes,0), COALESCE(error,''), created_at, COALESCE(completed_at,0), COALESCE(title,''), COALESCE(desk_id,'')`

func scanClip(r scanner) (*Clip, error) {
	c := &Clip{}
	if err := r.Scan(&c.ID, &c.InputID, &c.RequestedBy, &c.Seconds, &c.EndOffsetS, &c.Precise, &c.Destination, &c.Status,
		&c.RangeStartAt, &c.RangeEndAt, &c.LocalPath, &c.StorageID, &c.ObjectKey, &c.Bytes, &c.Error, &c.CreatedAt, &c.CompletedAt,
		&c.Title, &c.DeskID); err != nil {
		return nil, notFound(err)
	}
	c.HasLocal = c.LocalPath != ""
	return c, nil
}

func (s *Store) CreateClip(ctx context.Context, c *Clip) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO clips (id, input_id, requested_by, seconds, end_offset_s, precise, destination,
		status, created_at, title, desk_id) VALUES (?,?,?,?,?,?,?,?,?,?,?)`, c.ID, nullStr(c.InputID), nullStr(c.RequestedBy), c.Seconds,
		c.EndOffsetS, b2i(c.Precise), c.Destination, c.Status, c.CreatedAt, nullStr(c.Title), nullStr(c.DeskID))
	return err
}

// SetClipTitle renames a clip.
func (s *Store) SetClipTitle(ctx context.Context, id, title string) error {
	return affected(s.DB.ExecContext(ctx, `UPDATE clips SET title = ? WHERE id = ?`, nullStr(title), id))
}

// ListDeskClips returns the clips made through a clip desk, newest first.
func (s *Store) ListDeskClips(ctx context.Context, deskID string, limit int) ([]*Clip, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+clipCols+` FROM clips WHERE desk_id = ? ORDER BY created_at DESC LIMIT ?`, deskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Clip{}
	for rows.Next() {
		c, err := scanClip(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountDeskClipsSince counts a desk's clips created after t (unix ms), for rate limiting.
func (s *Store) CountDeskClipsSince(ctx context.Context, deskID string, t int64) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM clips WHERE desk_id = ? AND created_at > ?`, deskID, t).Scan(&n)
	return n, err
}

func (s *Store) UpdateClip(ctx context.Context, c *Clip) error {
	return affected(s.DB.ExecContext(ctx, `UPDATE clips SET status=?, range_start_at=?, range_end_at=?, local_path=?, storage_id=?,
		object_key=?, bytes=?, error=?, completed_at=? WHERE id=?`, c.Status, nullInt64(c.RangeStartAt), nullInt64(c.RangeEndAt),
		nullStr(c.LocalPath), nullStr(c.StorageID), nullStr(c.ObjectKey), nullInt64(c.Bytes), nullStr(c.Error), nullInt64(c.CompletedAt), c.ID))
}

func (s *Store) GetClip(ctx context.Context, id string) (*Clip, error) {
	return scanClip(s.DB.QueryRowContext(ctx, `SELECT `+clipCols+` FROM clips WHERE id = ?`, id))
}

func (s *Store) ListClips(ctx context.Context, inputID string, limit int) ([]*Clip, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q, args := `SELECT `+clipCols+` FROM clips`, []any{}
	if inputID != "" {
		q += ` WHERE input_id = ?`
		args = append(args, inputID)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY created_at DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Clip{}
	for rows.Next() {
		c, err := scanClip(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) DeleteClip(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM clips WHERE id = ?`, id))
}

// ── upload jobs ─────────────────────────────────────────────────────────────

type UploadJob struct {
	ID            string
	StorageID     string
	SubjectType   string // recording_file | clip
	SubjectID     string
	LocalPath     string
	ObjectKey     string
	Status        string
	Attempts      int
	NextAttemptAt int64
	Error         string
	DeleteLocal   bool // not persisted: decided by the subject when the job completes
}

func (s *Store) QueueUpload(ctx context.Context, j *UploadJob) error {
	now := NowMS()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO upload_jobs (id, storage_id, subject_type, subject_id, local_path, object_key, status,
		attempts, next_attempt_at, created_at, updated_at) VALUES (?,?,?,?,?,?,'queued',0,?,?,?)`, j.ID, j.StorageID, j.SubjectType,
		j.SubjectID, j.LocalPath, j.ObjectKey, now, now, now)
	return err
}

// NextUploads returns due jobs (queued, or uploading jobs orphaned by a restart).
func (s *Store) NextUploads(ctx context.Context, limit int) ([]*UploadJob, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, storage_id, subject_type, subject_id, local_path, object_key, status, attempts,
		next_attempt_at, COALESCE(error,'') FROM upload_jobs WHERE status IN ('queued','uploading') AND next_attempt_at <= ?
		ORDER BY next_attempt_at LIMIT ?`, NowMS(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*UploadJob
	for rows.Next() {
		j := &UploadJob{}
		if err := rows.Scan(&j.ID, &j.StorageID, &j.SubjectType, &j.SubjectID, &j.LocalPath, &j.ObjectKey, &j.Status, &j.Attempts,
			&j.NextAttemptAt, &j.Error); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) UpdateUpload(ctx context.Context, j *UploadJob) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE upload_jobs SET status=?, attempts=?, next_attempt_at=?, error=?, updated_at=? WHERE id=?`,
		j.Status, j.Attempts, j.NextAttemptAt, nullStr(j.Error), NowMS(), j.ID)
	return err
}

// ── settings ────────────────────────────────────────────────────────────────

func (s *Store) GetSetting(ctx context.Context, key string, dst any) (bool, error) {
	var v string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(v), dst)
}

func (s *Store) SetSetting(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at) VALUES (?,?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, key, string(b), NowMS())
	return err
}

func nullInt64(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}
