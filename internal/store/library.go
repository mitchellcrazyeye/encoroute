package store

import "context"

// MediaItem is an uploaded video or audio file in the media library. Files are prepared once on
// upload (copied when their codecs already fit, encoded once otherwise) so playing them never
// encodes.
type MediaItem struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Kind           string `json:"kind"`   // video | audio
	Status         string `json:"status"` // processing | ready | failed
	Error          string `json:"error,omitempty"`
	OriginalName   string `json:"original_name"`
	OriginalBytes  int64  `json:"original_bytes"`
	Level          string `json:"level"` // original | normalize | background
	Path           string `json:"-"`
	Bytes          int64  `json:"bytes"`
	DurationMS     int64  `json:"duration_ms"`
	Width          int    `json:"width,omitempty"`
	Height         int    `json:"height,omitempty"`
	VideoCodec     string `json:"video_codec,omitempty"`
	AudioCodec     string `json:"audio_codec,omitempty"`
	VideoConverted bool   `json:"video_converted"`
	AudioConverted bool   `json:"audio_converted"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

const mediaCols = `id, name, kind, status, COALESCE(error,''), original_name, original_bytes, level, COALESCE(path,''), bytes,
	duration_ms, width, height, COALESCE(video_codec,''), COALESCE(audio_codec,''), video_converted, audio_converted,
	created_at, updated_at`

func scanMedia(r scanner) (*MediaItem, error) {
	m := &MediaItem{}
	if err := r.Scan(&m.ID, &m.Name, &m.Kind, &m.Status, &m.Error, &m.OriginalName, &m.OriginalBytes, &m.Level, &m.Path,
		&m.Bytes, &m.DurationMS, &m.Width, &m.Height, &m.VideoCodec, &m.AudioCodec, &m.VideoConverted, &m.AudioConverted,
		&m.CreatedAt, &m.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	return m, nil
}

// SaveMedia inserts or updates a media item.
func (s *Store) SaveMedia(ctx context.Context, m *MediaItem, insert bool) error {
	m.UpdatedAt = NowMS()
	if insert {
		if m.CreatedAt == 0 {
			m.CreatedAt = m.UpdatedAt
		}
		_, err := s.DB.ExecContext(ctx, `INSERT INTO media_items (id, name, kind, status, error, original_name, original_bytes,
			level, path, bytes, duration_ms, width, height, video_codec, audio_codec, video_converted, audio_converted,
			created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			m.ID, m.Name, m.Kind, m.Status, nullStr(m.Error), m.OriginalName, m.OriginalBytes, m.Level, nullStr(m.Path), m.Bytes,
			m.DurationMS, m.Width, m.Height, nullStr(m.VideoCodec), nullStr(m.AudioCodec), b2i(m.VideoConverted),
			b2i(m.AudioConverted), m.CreatedAt, m.UpdatedAt)
		return err
	}
	return affected(s.DB.ExecContext(ctx, `UPDATE media_items SET name=?, kind=?, status=?, error=?, level=?, path=?, bytes=?,
		duration_ms=?, width=?, height=?, video_codec=?, audio_codec=?, video_converted=?, audio_converted=?, updated_at=?
		WHERE id=?`,
		m.Name, m.Kind, m.Status, nullStr(m.Error), m.Level, nullStr(m.Path), m.Bytes, m.DurationMS, m.Width, m.Height,
		nullStr(m.VideoCodec), nullStr(m.AudioCodec), b2i(m.VideoConverted), b2i(m.AudioConverted), m.UpdatedAt, m.ID))
}

// GetMedia returns one media item.
func (s *Store) GetMedia(ctx context.Context, id string) (*MediaItem, error) {
	return scanMedia(s.DB.QueryRowContext(ctx, `SELECT `+mediaCols+` FROM media_items WHERE id = ?`, id))
}

// ListMedia returns the library, newest first.
func (s *Store) ListMedia(ctx context.Context) ([]*MediaItem, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+mediaCols+` FROM media_items ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*MediaItem{}
	for rows.Next() {
		m, err := scanMedia(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteMedia removes a media item's row.
func (s *Store) DeleteMedia(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM media_items WHERE id = ?`, id))
}

// FailUnfinishedMedia marks items whose preparation was cut short by a restart as failed.
func (s *Store) FailUnfinishedMedia(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE media_items SET status='failed', error='interrupted by a restart: upload it again',
		updated_at=? WHERE status='processing'`, NowMS())
	return err
}
