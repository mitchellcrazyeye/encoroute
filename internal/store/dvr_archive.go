package store

import (
	"context"
	"encoding/json"
)

// DVRChunk is a run of DVR segments that aged out of an input's window and was archived to a
// storage target as one MPEG-TS object (the segments joined byte for byte).
type DVRChunk struct {
	ID        string        `json:"id"`
	InputID   string        `json:"input_id"`
	InputName string        `json:"input_name"`
	StorageID string        `json:"storage_id,omitempty"`
	ObjectKey string        `json:"object_key"`
	Status    string        `json:"status"` // pending (staged on this server) | archived | failed
	LocalDir  string        `json:"-"`
	Epoch     string        `json:"epoch"`
	StartAt   int64         `json:"start_at"`
	EndAt     int64         `json:"end_at"`
	Bytes     int64         `json:"bytes"`
	Segments  []DVRChunkSeg `json:"-"`
	ExpiresAt int64         `json:"expires_at,omitempty"`
	Error     string        `json:"error,omitempty"`
	CreatedAt int64         `json:"created_at"`
}

// DVRChunkSeg is one segment inside a chunk.
type DVRChunkSeg struct {
	Start  int64   `json:"s"`           // unix ms
	Dur    int64   `json:"d"`           // ms
	Offset int64   `json:"o"`           // byte offset in the chunk
	Bytes  int64   `json:"b"`           // length in bytes
	Disc   bool    `json:"x,omitempty"` // timestamps restart here
	Keys   []int64 `json:"k,omitempty"` // keyframe offsets (ms) from Start
}

const chunkCols = `id, input_id, input_name, COALESCE(storage_id,''), object_key, status, COALESCE(local_dir,''), epoch,
	start_at, end_at, bytes, segments, expires_at, COALESCE(error,''), created_at`

func scanChunk(r scanner) (*DVRChunk, error) {
	c := &DVRChunk{}
	var segs string
	if err := r.Scan(&c.ID, &c.InputID, &c.InputName, &c.StorageID, &c.ObjectKey, &c.Status, &c.LocalDir, &c.Epoch,
		&c.StartAt, &c.EndAt, &c.Bytes, &segs, &c.ExpiresAt, &c.Error, &c.CreatedAt); err != nil {
		return nil, notFound(err)
	}
	_ = json.Unmarshal([]byte(segs), &c.Segments)
	return c, nil
}

func (s *Store) CreateDVRChunk(ctx context.Context, c *DVRChunk) error {
	if c.CreatedAt == 0 {
		c.CreatedAt = NowMS()
	}
	segs, _ := json.Marshal(c.Segments)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO dvr_archive_chunks (id, input_id, input_name, storage_id, object_key, status,
		local_dir, epoch, start_at, end_at, bytes, segments, expires_at, error, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.ID, c.InputID, c.InputName, nullStr(c.StorageID), c.ObjectKey, c.Status, nullStr(c.LocalDir), c.Epoch, c.StartAt, c.EndAt,
		c.Bytes, string(segs), c.ExpiresAt, nullStr(c.Error), c.CreatedAt)
	return err
}

// UpdateDVRChunk saves the upload state of a chunk.
func (s *Store) UpdateDVRChunk(ctx context.Context, c *DVRChunk) error {
	return affected(s.DB.ExecContext(ctx, `UPDATE dvr_archive_chunks SET storage_id=?, object_key=?, status=?, local_dir=?, error=?
		WHERE id=?`, nullStr(c.StorageID), c.ObjectKey, c.Status, nullStr(c.LocalDir), nullStr(c.Error), c.ID))
}

func (s *Store) GetDVRChunk(ctx context.Context, id string) (*DVRChunk, error) {
	return scanChunk(s.DB.QueryRowContext(ctx, `SELECT `+chunkCols+` FROM dvr_archive_chunks WHERE id = ?`, id))
}

func (s *Store) queryChunks(ctx context.Context, q string, args ...any) ([]*DVRChunk, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+chunkCols+` FROM dvr_archive_chunks `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*DVRChunk{}
	for rows.Next() {
		c, err := scanChunk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DVRChunksBetween returns an input's chunks overlapping [from, to) (unix ms), oldest first.
func (s *Store) DVRChunksBetween(ctx context.Context, inputID string, from, to int64) ([]*DVRChunk, error) {
	return s.queryChunks(ctx, `WHERE input_id = ? AND end_at > ? AND start_at < ? ORDER BY start_at`, inputID, from, to)
}

// ExpiredDVRChunks returns chunks whose retention has run out.
func (s *Store) ExpiredDVRChunks(ctx context.Context, now int64, limit int) ([]*DVRChunk, error) {
	return s.queryChunks(ctx, `WHERE expires_at > 0 AND expires_at <= ? ORDER BY expires_at LIMIT ?`, now, limit)
}

// FailedDVRChunks returns chunks whose upload gave up.
func (s *Store) FailedDVRChunks(ctx context.Context) ([]*DVRChunk, error) {
	return s.queryChunks(ctx, `WHERE status = 'failed' ORDER BY start_at`)
}

func (s *Store) DeleteDVRChunk(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM dvr_archive_chunks WHERE id = ?`, id))
}

// SetDVRArchiveRetention recomputes the expiry of an input's archived chunks (keepS 0 = keep).
func (s *Store) SetDVRArchiveRetention(ctx context.Context, inputID string, keepS int) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE dvr_archive_chunks SET expires_at = CASE WHEN ? > 0 THEN end_at + ? * 1000 ELSE 0 END
		WHERE input_id = ?`, keepS, keepS, inputID)
	return err
}

// DVRSpan is a stretch of archived footage without gaps.
type DVRSpan struct {
	StartAt int64 `json:"start_at"`
	EndAt   int64 `json:"end_at"`
	Bytes   int64 `json:"bytes"`
}

// DVRArchiveSummary describes an input's archive.
type DVRArchiveSummary struct {
	InputID   string    `json:"input_id"`
	InputName string    `json:"input_name"`
	Chunks    int       `json:"chunks"`
	Bytes     int64     `json:"bytes"`
	Pending   int       `json:"pending"` // staged here, not uploaded yet
	Failed    int       `json:"failed"`
	OldestAt  int64     `json:"oldest_at,omitempty"`
	NewestAt  int64     `json:"newest_at,omitempty"`
	Spans     []DVRSpan `json:"spans"`
}

// DVRArchiveSummary merges an input's chunks into spans; gaps shorter than gapMS are joined.
func (s *Store) DVRArchiveSummary(ctx context.Context, inputID string, gapMS int64) (*DVRArchiveSummary, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT input_name, status, start_at, end_at, bytes FROM dvr_archive_chunks
		WHERE input_id = ? ORDER BY start_at`, inputID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sum := &DVRArchiveSummary{InputID: inputID, Spans: []DVRSpan{}}
	for rows.Next() {
		var status string
		var sp DVRSpan
		if err := rows.Scan(&sum.InputName, &status, &sp.StartAt, &sp.EndAt, &sp.Bytes); err != nil {
			return nil, err
		}
		sum.Chunks++
		sum.Bytes += sp.Bytes
		switch status {
		case "pending":
			sum.Pending++
		case "failed":
			sum.Failed++
		}
		if n := len(sum.Spans); n > 0 && sp.StartAt-sum.Spans[n-1].EndAt <= gapMS {
			last := &sum.Spans[n-1]
			last.EndAt = max(last.EndAt, sp.EndAt)
			last.Bytes += sp.Bytes
			continue
		}
		sum.Spans = append(sum.Spans, sp)
	}
	if n := len(sum.Spans); n > 0 {
		sum.OldestAt, sum.NewestAt = sum.Spans[0].StartAt, sum.Spans[n-1].EndAt
	}
	return sum, rows.Err()
}
