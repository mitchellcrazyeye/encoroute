package store

import (
	"context"
	"encoding/json"
)

// Input is an ingest endpoint (push, pull or test source).
type Input struct {
	ID                     string          `json:"id"`
	Name                   string          `json:"name"`
	Slug                   string          `json:"slug"`
	Mode                   string          `json:"mode"`     // push | pull | test | file
	Protocol               string          `json:"protocol"` // rtmp, rtmps, srt, rtsp, rtsps, hls, llhls, whip, test
	SourceURL              string          `json:"source_url,omitempty"`
	SourceSecretEnc        []byte          `json:"-"`
	SRTMode                string          `json:"srt_mode,omitempty"`
	SRTLatencyMS           int             `json:"srt_latency_ms,omitempty"`
	StreamKeyHash          []byte          `json:"-"`
	StreamKeyPrefix        string          `json:"stream_key_prefix,omitempty"`
	TestOptions            json.RawMessage `json:"test_options,omitempty"`
	MediaOptions           json.RawMessage `json:"media_options,omitempty"` // file inputs: playlist and playback settings
	Enabled                bool            `json:"enabled"`
	OnDemand               bool            `json:"on_demand"`
	OnDemandStartTimeoutMS int             `json:"on_demand_start_timeout_ms"`
	OnDemandCloseAfterMS   int             `json:"on_demand_close_after_ms"`
	BackupInputID          string          `json:"backup_input_id,omitempty"`
	SlateID                string          `json:"slate_id,omitempty"`
	FailoverEnabled        bool            `json:"failover_enabled"` // off: no backup or slate, the stream ends when the signal does
	FailoverTimeoutMS      int             `json:"failover_timeout_ms"`
	RestoreAfterMS         int             `json:"restore_after_ms"`
	DVREnabled             bool            `json:"dvr_enabled"`
	DVRWindowS             int             `json:"dvr_window_s"`
	RecordEnabled          bool            `json:"record_enabled"`
	RecordFormat           string          `json:"record_format"`
	RecordRotate           string          `json:"record_rotate"`
	RecordStorageID        string          `json:"record_storage_id,omitempty"`
	RecordDeleteLocal      bool            `json:"record_delete_local"`
	DVRArchiveStorageID    string          `json:"dvr_archive_storage_id,omitempty"` // archive footage that ages out of the window
	DVRArchiveKeepS        int             `json:"dvr_archive_keep_s"`               // total age kept in the archive, 0 = until deleted
	Tags                   []string        `json:"tags"`
	UIPosition             json.RawMessage `json:"ui_position,omitempty"`
	CreatedAt              int64           `json:"created_at"`
	UpdatedAt              int64           `json:"updated_at"`
}

const inputCols = `id, name, slug, mode, protocol, COALESCE(source_url,''), source_secret_enc, COALESCE(srt_mode,''),
	COALESCE(srt_latency_ms,0), stream_key_hash, COALESCE(stream_key_prefix,''), test_options, enabled, on_demand,
	on_demand_start_timeout_ms, on_demand_close_after_ms, COALESCE(backup_input_id,''), COALESCE(slate_id,''),
	failover_timeout_ms, restore_after_ms, dvr_enabled, dvr_window_s, record_enabled, record_format, record_rotate,
	COALESCE(record_storage_id,''), record_delete_local, tags, ui_position, created_at, updated_at, failover_enabled, media_options,
	COALESCE(dvr_archive_storage_id,''), dvr_archive_keep_s`

func scanInput(r scanner) (*Input, error) {
	in := &Input{}
	var testOpts, mediaOpts, tags, ui *string
	err := r.Scan(&in.ID, &in.Name, &in.Slug, &in.Mode, &in.Protocol, &in.SourceURL, &in.SourceSecretEnc, &in.SRTMode,
		&in.SRTLatencyMS, &in.StreamKeyHash, &in.StreamKeyPrefix, &testOpts, &in.Enabled, &in.OnDemand,
		&in.OnDemandStartTimeoutMS, &in.OnDemandCloseAfterMS, &in.BackupInputID, &in.SlateID, &in.FailoverTimeoutMS,
		&in.RestoreAfterMS, &in.DVREnabled, &in.DVRWindowS, &in.RecordEnabled, &in.RecordFormat, &in.RecordRotate, &in.RecordStorageID,
		&in.RecordDeleteLocal, &tags, &ui, &in.CreatedAt, &in.UpdatedAt, &in.FailoverEnabled, &mediaOpts,
		&in.DVRArchiveStorageID, &in.DVRArchiveKeepS)
	if err != nil {
		return nil, notFound(err)
	}
	if testOpts != nil {
		in.TestOptions = json.RawMessage(*testOpts)
	}
	if mediaOpts != nil {
		in.MediaOptions = json.RawMessage(*mediaOpts)
	}
	if ui != nil {
		in.UIPosition = json.RawMessage(*ui)
	}
	in.Tags = []string{}
	if tags != nil {
		_ = json.Unmarshal([]byte(*tags), &in.Tags)
	}
	return in, nil
}

func rawOrNil(r json.RawMessage) any {
	if len(r) == 0 || string(r) == "null" {
		return nil
	}
	return string(r)
}

func (s *Store) SaveInput(ctx context.Context, in *Input, insert bool) error {
	in.UpdatedAt = NowMS()
	tags, _ := json.Marshal(in.Tags)
	if in.Tags == nil {
		tags = []byte("[]")
	}
	var err error
	if insert {
		if in.CreatedAt == 0 {
			in.CreatedAt = in.UpdatedAt
		}
		_, err = s.DB.ExecContext(ctx, `INSERT INTO inputs (id, name, slug, mode, protocol, source_url, source_secret_enc, srt_mode,
			srt_latency_ms, stream_key_hash, stream_key_prefix, test_options, enabled, on_demand, on_demand_start_timeout_ms,
			on_demand_close_after_ms, backup_input_id, slate_id, failover_timeout_ms, restore_after_ms, dvr_enabled, dvr_window_s,
			record_enabled, record_format, record_rotate, record_storage_id, record_delete_local, tags, ui_position, created_at, updated_at,
			failover_enabled, media_options, dvr_archive_storage_id, dvr_archive_keep_s)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			in.ID, in.Name, in.Slug, in.Mode, in.Protocol, nullStr(in.SourceURL), in.SourceSecretEnc, nullStr(in.SRTMode),
			nullInt(in.SRTLatencyMS), in.StreamKeyHash, nullStr(in.StreamKeyPrefix), rawOrNil(in.TestOptions), b2i(in.Enabled),
			b2i(in.OnDemand), in.OnDemandStartTimeoutMS, in.OnDemandCloseAfterMS, nullStr(in.BackupInputID), nullStr(in.SlateID),
			in.FailoverTimeoutMS, in.RestoreAfterMS, b2i(in.DVREnabled), in.DVRWindowS, b2i(in.RecordEnabled), in.RecordFormat, in.RecordRotate,
			nullStr(in.RecordStorageID), b2i(in.RecordDeleteLocal), string(tags), rawOrNil(in.UIPosition),
			in.CreatedAt, in.UpdatedAt, b2i(in.FailoverEnabled), rawOrNil(in.MediaOptions), nullStr(in.DVRArchiveStorageID), in.DVRArchiveKeepS)
	} else {
		err = affected(s.DB.ExecContext(ctx, `UPDATE inputs SET name=?, slug=?, mode=?, protocol=?, source_url=?, source_secret_enc=?,
			srt_mode=?, srt_latency_ms=?, stream_key_hash=?, stream_key_prefix=?, test_options=?, enabled=?, on_demand=?,
			on_demand_start_timeout_ms=?, on_demand_close_after_ms=?, backup_input_id=?, slate_id=?, failover_timeout_ms=?,
			restore_after_ms=?, dvr_enabled=?, dvr_window_s=?, record_enabled=?, record_format=?, record_rotate=?, record_storage_id=?,
			record_delete_local=?, tags=?, ui_position=?, updated_at=?, failover_enabled=?, media_options=?, dvr_archive_storage_id=?, dvr_archive_keep_s=? WHERE id=?`,
			in.Name, in.Slug, in.Mode, in.Protocol, nullStr(in.SourceURL), in.SourceSecretEnc, nullStr(in.SRTMode),
			nullInt(in.SRTLatencyMS), in.StreamKeyHash, nullStr(in.StreamKeyPrefix), rawOrNil(in.TestOptions), b2i(in.Enabled),
			b2i(in.OnDemand), in.OnDemandStartTimeoutMS, in.OnDemandCloseAfterMS, nullStr(in.BackupInputID), nullStr(in.SlateID),
			in.FailoverTimeoutMS, in.RestoreAfterMS, b2i(in.DVREnabled), in.DVRWindowS, b2i(in.RecordEnabled), in.RecordFormat, in.RecordRotate,
			nullStr(in.RecordStorageID), b2i(in.RecordDeleteLocal), string(tags), rawOrNil(in.UIPosition),
			in.UpdatedAt, b2i(in.FailoverEnabled), rawOrNil(in.MediaOptions), nullStr(in.DVRArchiveStorageID), in.DVRArchiveKeepS, in.ID))
	}
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func nullInt(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

func (s *Store) GetInput(ctx context.Context, id string) (*Input, error) {
	return scanInput(s.DB.QueryRowContext(ctx, `SELECT `+inputCols+` FROM inputs WHERE id = ?`, id))
}

func (s *Store) GetInputBySlug(ctx context.Context, slug string) (*Input, error) {
	return scanInput(s.DB.QueryRowContext(ctx, `SELECT `+inputCols+` FROM inputs WHERE slug = ?`, slug))
}

func (s *Store) GetInputByKeyPrefix(ctx context.Context, prefix string) (*Input, error) {
	return scanInput(s.DB.QueryRowContext(ctx, `SELECT `+inputCols+` FROM inputs WHERE stream_key_prefix = ?`, prefix))
}

func (s *Store) ListInputs(ctx context.Context) ([]*Input, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+inputCols+` FROM inputs ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Input{}
	for rows.Next() {
		in, err := scanInput(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

func (s *Store) DeleteInput(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM inputs WHERE id = ?`, id))
}

// Route is a processing path from an input to outputs (passthrough when ProfileID is empty).
type Route struct {
	ID        string          `json:"id"`
	InputID   string          `json:"input_id"`
	Name      string          `json:"name"`
	ProfileID string          `json:"profile_id,omitempty"`
	AudioMap  json.RawMessage `json:"audio_map,omitempty"`
	// AudioInputID takes the route's audio from another input (replacing or adding to its own).
	AudioInputID string          `json:"audio_input_id,omitempty"`
	AudioMode    string          `json:"audio_mode"` // replace | add
	Enabled      bool            `json:"enabled"`
	UIPosition   json.RawMessage `json:"ui_position,omitempty"`
	CreatedAt    int64           `json:"created_at"`
	UpdatedAt    int64           `json:"updated_at"`
}

const routeCols = `id, input_id, name, COALESCE(profile_id,''), audio_map, enabled, ui_position, created_at, updated_at,
	COALESCE(audio_input_id,''), audio_mode`

func scanRoute(r scanner) (*Route, error) {
	rt := &Route{}
	var am, ui *string
	if err := r.Scan(&rt.ID, &rt.InputID, &rt.Name, &rt.ProfileID, &am, &rt.Enabled, &ui, &rt.CreatedAt, &rt.UpdatedAt,
		&rt.AudioInputID, &rt.AudioMode); err != nil {
		return nil, notFound(err)
	}
	if am != nil {
		rt.AudioMap = json.RawMessage(*am)
	}
	if ui != nil {
		rt.UIPosition = json.RawMessage(*ui)
	}
	return rt, nil
}

func (s *Store) SaveRoute(ctx context.Context, rt *Route, insert bool) error {
	rt.UpdatedAt = NowMS()
	if rt.AudioMode == "" {
		rt.AudioMode = "replace"
	}
	var err error
	if insert {
		if rt.CreatedAt == 0 {
			rt.CreatedAt = rt.UpdatedAt
		}
		_, err = s.DB.ExecContext(ctx, `INSERT INTO routes (id, input_id, name, profile_id, audio_map, enabled, ui_position, created_at, updated_at,
			audio_input_id, audio_mode)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, rt.ID, rt.InputID, rt.Name, nullStr(rt.ProfileID), rawOrNil(rt.AudioMap), b2i(rt.Enabled),
			rawOrNil(rt.UIPosition), rt.CreatedAt, rt.UpdatedAt, nullStr(rt.AudioInputID), rt.AudioMode)
	} else {
		err = affected(s.DB.ExecContext(ctx, `UPDATE routes SET name=?, profile_id=?, audio_map=?, enabled=?, ui_position=?, updated_at=?,
			audio_input_id=?, audio_mode=? WHERE id=?`,
			rt.Name, nullStr(rt.ProfileID), rawOrNil(rt.AudioMap), b2i(rt.Enabled), rawOrNil(rt.UIPosition), rt.UpdatedAt,
			nullStr(rt.AudioInputID), rt.AudioMode, rt.ID))
	}
	return err
}

func (s *Store) GetRoute(ctx context.Context, id string) (*Route, error) {
	return scanRoute(s.DB.QueryRowContext(ctx, `SELECT `+routeCols+` FROM routes WHERE id = ?`, id))
}

// ListRoutes lists routes, optionally for one input.
func (s *Store) ListRoutes(ctx context.Context, inputID string) ([]*Route, error) {
	q, args := `SELECT `+routeCols+` FROM routes`, []any{}
	if inputID != "" {
		q += ` WHERE input_id = ?`
		args = append(args, inputID)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Route{}
	for rows.Next() {
		rt, err := scanRoute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, rows.Err()
}

func (s *Store) DeleteRoute(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM routes WHERE id = ?`, id))
}

// Output is a destination (push) or a playback endpoint (pull) on a route.
type Output struct {
	ID               string          `json:"id"`
	RouteID          string          `json:"route_id"`
	Rendition        string          `json:"rendition,omitempty"`
	Name             string          `json:"name"`
	Mode             string          `json:"mode"`     // push | pull
	Protocol         string          `json:"protocol"` // rtmp, rtmps, srt, rtsp, rtsps, hls, llhls, whep
	URL              string          `json:"url,omitempty"`
	StreamKeyEnc     []byte          `json:"-"`
	KeyID            string          `json:"-"`
	SRTMode          string          `json:"srt_mode,omitempty"`
	SRTPassphraseEnc []byte          `json:"-"`
	Access           string          `json:"access"` // public | token
	Enabled          bool            `json:"enabled"`
	ReconnectMaxS    int             `json:"reconnect_max_s"`
	UIPosition       json.RawMessage `json:"ui_position,omitempty"`
	CreatedAt        int64           `json:"created_at"`
	UpdatedAt        int64           `json:"updated_at"`
}

const outputCols = `id, route_id, COALESCE(rendition,''), name, mode, protocol, COALESCE(url,''), stream_key_enc, COALESCE(key_id,''),
	COALESCE(srt_mode,''), srt_passphrase_enc, access, enabled, reconnect_max_s, ui_position, created_at, updated_at`

func scanOutput(r scanner) (*Output, error) {
	o := &Output{}
	var ui *string
	err := r.Scan(&o.ID, &o.RouteID, &o.Rendition, &o.Name, &o.Mode, &o.Protocol, &o.URL, &o.StreamKeyEnc, &o.KeyID,
		&o.SRTMode, &o.SRTPassphraseEnc, &o.Access, &o.Enabled, &o.ReconnectMaxS, &ui, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	if ui != nil {
		o.UIPosition = json.RawMessage(*ui)
	}
	return o, nil
}

func (s *Store) SaveOutput(ctx context.Context, o *Output, insert bool) error {
	o.UpdatedAt = NowMS()
	var err error
	if insert {
		if o.CreatedAt == 0 {
			o.CreatedAt = o.UpdatedAt
		}
		_, err = s.DB.ExecContext(ctx, `INSERT INTO outputs (id, route_id, rendition, name, mode, protocol, url, stream_key_enc, key_id,
			srt_mode, srt_passphrase_enc, access, enabled, reconnect_max_s, ui_position, created_at, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			o.ID, o.RouteID, nullStr(o.Rendition), o.Name, o.Mode, o.Protocol, nullStr(o.URL), o.StreamKeyEnc, nullStr(o.KeyID),
			nullStr(o.SRTMode), o.SRTPassphraseEnc, o.Access, b2i(o.Enabled), o.ReconnectMaxS, rawOrNil(o.UIPosition), o.CreatedAt, o.UpdatedAt)
	} else {
		err = affected(s.DB.ExecContext(ctx, `UPDATE outputs SET rendition=?, name=?, mode=?, protocol=?, url=?, stream_key_enc=?, key_id=?,
			srt_mode=?, srt_passphrase_enc=?, access=?, enabled=?, reconnect_max_s=?, ui_position=?, updated_at=? WHERE id=?`,
			nullStr(o.Rendition), o.Name, o.Mode, o.Protocol, nullStr(o.URL), o.StreamKeyEnc, nullStr(o.KeyID), nullStr(o.SRTMode),
			o.SRTPassphraseEnc, o.Access, b2i(o.Enabled), o.ReconnectMaxS, rawOrNil(o.UIPosition), o.UpdatedAt, o.ID))
	}
	return err
}

func (s *Store) GetOutput(ctx context.Context, id string) (*Output, error) {
	return scanOutput(s.DB.QueryRowContext(ctx, `SELECT `+outputCols+` FROM outputs WHERE id = ?`, id))
}

// ListOutputs lists outputs, optionally for one route.
func (s *Store) ListOutputs(ctx context.Context, routeID string) ([]*Output, error) {
	q, args := `SELECT `+outputCols+` FROM outputs`, []any{}
	if routeID != "" {
		q += ` WHERE route_id = ?`
		args = append(args, routeID)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Output{}
	for rows.Next() {
		o, err := scanOutput(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) DeleteOutput(ctx context.Context, id string) error {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM outputs WHERE id = ?`, id))
}
