-- +goose Up
-- Encoroute initial schema. Written for SQLite (WAL, foreign_keys=ON) and kept portable to PostgreSQL:
--   * ids are ULIDs (TEXT); timestamps are INTEGER unix milliseconds
--   * JSON stored as TEXT (switch to JSONB on Postgres via a dialect-specific migration if needed)
--   * secrets are AES-256-GCM ciphertext BLOBs (*_enc) with a key id for rotation
--   * booleans are INTEGER 0/1 with CHECK constraints
--   * node_id columns reserve room for multi-node clustering later

-- ───────────────────────────── identity & access ─────────────────────────────

CREATE TABLE users (
    id              TEXT PRIMARY KEY,
    email           TEXT NOT NULL UNIQUE,
    display_name    TEXT NOT NULL DEFAULT '',
    password_hash   TEXT NOT NULL,                         -- argon2id PHC string
    role            TEXT NOT NULL CHECK (role IN ('owner','admin','operator','viewer')),
    totp_secret_enc BLOB,                                  -- optional 2FA
    disabled        INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0,1)),
    last_login_at   INTEGER,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);

CREATE TABLE refresh_tokens (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    family_id    TEXT NOT NULL,                            -- rotation family; reuse => revoke family
    token_hash   BLOB NOT NULL UNIQUE,                     -- sha256 of opaque token
    user_agent   TEXT,
    ip           TEXT,
    expires_at   INTEGER NOT NULL,
    rotated_at   INTEGER,
    revoked_at   INTEGER,
    created_at   INTEGER NOT NULL
);
CREATE INDEX idx_refresh_tokens_user ON refresh_tokens(user_id);
CREATE INDEX idx_refresh_tokens_family ON refresh_tokens(family_id);

CREATE TABLE api_keys (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    environment   TEXT NOT NULL DEFAULT 'live' CHECK (environment IN ('live','test')),
    prefix        TEXT NOT NULL UNIQUE,                    -- visible part: enc_live_<prefix>_...
    key_hash      BLOB NOT NULL UNIQUE,                    -- sha256(full key)
    scopes        TEXT NOT NULL,                           -- JSON array of scope strings
    allowed_cidrs TEXT,                                    -- JSON array, NULL = any
    created_by    TEXT REFERENCES users(id) ON DELETE SET NULL,
    expires_at    INTEGER,
    last_used_at  INTEGER,
    last_used_ip  TEXT,
    revoked_at    INTEGER,
    created_at    INTEGER NOT NULL
);

CREATE TABLE audit_log (
    id          TEXT PRIMARY KEY,
    actor_type  TEXT NOT NULL CHECK (actor_type IN ('user','api_key','system')),
    actor_id    TEXT,
    action      TEXT NOT NULL,                             -- e.g. input.update
    entity_type TEXT NOT NULL,
    entity_id   TEXT,
    ip          TEXT,
    diff        TEXT,                                      -- JSON patch
    created_at  INTEGER NOT NULL
);
CREATE INDEX idx_audit_entity ON audit_log(entity_type, entity_id);
CREATE INDEX idx_audit_created ON audit_log(created_at);

-- ───────────────────────────── storage & assets ─────────────────────────────

CREATE TABLE storage_targets (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    kind            TEXT NOT NULL CHECK (kind IN ('local','s3')),
    endpoint        TEXT,                                  -- s3: https://<acct>.r2.cloudflarestorage.com, http://minio:9000
    region          TEXT,
    bucket          TEXT,
    path_prefix     TEXT NOT NULL DEFAULT '',
    force_path_style INTEGER NOT NULL DEFAULT 0 CHECK (force_path_style IN (0,1)),
    access_key_enc  BLOB,
    secret_key_enc  BLOB,
    key_id          TEXT,                                  -- master-key id used for *_enc
    public_base_url TEXT,                                  -- CDN/public URL; NULL => presigned
    is_default      INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0,1)),
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);

CREATE TABLE slates (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    source_path  TEXT NOT NULL,                            -- uploaded mp4/png under /data/slates
    kind         TEXT NOT NULL CHECK (kind IN ('video','image')),
    audio        TEXT NOT NULL DEFAULT 'silence' CHECK (audio IN ('silence','source','tone')),
    duration_ms  INTEGER,
    is_builtin   INTEGER NOT NULL DEFAULT 0 CHECK (is_builtin IN (0,1)),
    created_at   INTEGER NOT NULL
);
-- Conformed slate renditions (cache), keyed by the target codec-parameter hash.
CREATE TABLE slate_renditions (
    id          TEXT PRIMARY KEY,
    slate_id    TEXT NOT NULL REFERENCES slates(id) ON DELETE CASCADE,
    params_hash TEXT NOT NULL,
    params      TEXT NOT NULL,                             -- JSON: codec/profile/level/WxH/fps/audio
    path        TEXT NOT NULL,
    status      TEXT NOT NULL CHECK (status IN ('pending','ready','failed')),
    created_at  INTEGER NOT NULL,
    UNIQUE (slate_id, params_hash)
);

-- ───────────────────────────── transcoding ─────────────────────────────

CREATE TABLE transcode_profiles (
    id             TEXT PRIMARY KEY,
    name           TEXT NOT NULL UNIQUE,
    hw_accel       TEXT NOT NULL DEFAULT 'auto' CHECK (hw_accel IN ('auto','none','nvenc','qsv','vaapi')),
    audio_codec    TEXT CHECK (audio_codec IN ('copy','aac','opus','mp3','ac3')),
    audio_bitrate  INTEGER,
    audio_rate     INTEGER,                                -- resample target Hz
    loudnorm       INTEGER NOT NULL DEFAULT 0 CHECK (loudnorm IN (0,1)),
    extra          TEXT,                                   -- JSON: advanced overrides (validated allow-list)
    is_builtin     INTEGER NOT NULL DEFAULT 0 CHECK (is_builtin IN (0,1)),
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);

-- One row per ladder rung; single-rung profiles have exactly one.
CREATE TABLE profile_renditions (
    id            TEXT PRIMARY KEY,
    profile_id    TEXT NOT NULL REFERENCES transcode_profiles(id) ON DELETE CASCADE,
    position      INTEGER NOT NULL,
    name          TEXT NOT NULL,                           -- e.g. 720p
    video_codec   TEXT NOT NULL CHECK (video_codec IN ('copy','h264','h265','av1','vp9')),
    width         INTEGER,
    height        INTEGER,
    scale_mode    TEXT NOT NULL DEFAULT 'fit' CHECK (scale_mode IN ('fit','fill','stretch')),
    fps           TEXT,                                    -- '30', '30000/1001', NULL = source
    fps_mode      TEXT NOT NULL DEFAULT 'drop_dup' CHECK (fps_mode IN ('drop_dup','interpolate')),
    rate_control  TEXT NOT NULL DEFAULT 'cbr' CHECK (rate_control IN ('cbr','vbr','crf')),
    bitrate       INTEGER,
    max_bitrate   INTEGER,
    gop_seconds   REAL NOT NULL DEFAULT 2.0,
    b_frames      INTEGER NOT NULL DEFAULT 0,
    preset        TEXT,
    h264_profile  TEXT,
    UNIQUE (profile_id, position)
);

-- ───────────────────────────── signal graph ─────────────────────────────

CREATE TABLE inputs (
    id                    TEXT PRIMARY KEY,
    node_id               TEXT,
    name                  TEXT NOT NULL,
    slug                  TEXT NOT NULL UNIQUE,            -- used in URLs: rtmp://host/live/<slug>
    mode                  TEXT NOT NULL CHECK (mode IN ('push','pull','test')),
    protocol              TEXT NOT NULL CHECK (protocol IN ('rtmp','rtmps','srt','rtsp','rtsps','hls','llhls','whip','test')),
    source_url            TEXT,                            -- pull URL or test://1080p60
    source_secret_enc     BLOB,                            -- credentials embedded in pull URL / SRT passphrase
    srt_mode              TEXT CHECK (srt_mode IN ('caller','listener','rendezvous')),
    srt_latency_ms        INTEGER,
    stream_key_hash       BLOB,                            -- push auth; plaintext shown once on rotate
    stream_key_prefix     TEXT,
    test_options          TEXT,                            -- JSON: pattern, tone_hz, level_dbfs, label
    enabled               INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    on_demand             INTEGER NOT NULL DEFAULT 0 CHECK (on_demand IN (0,1)),
    on_demand_start_timeout_ms INTEGER NOT NULL DEFAULT 10000,
    on_demand_close_after_ms   INTEGER NOT NULL DEFAULT 10000,
    -- failover
    backup_input_id       TEXT REFERENCES inputs(id) ON DELETE SET NULL,
    slate_id              TEXT REFERENCES slates(id) ON DELETE SET NULL,
    failover_timeout_ms   INTEGER NOT NULL DEFAULT 1500,
    restore_after_ms      INTEGER NOT NULL DEFAULT 3000,
    bitrate_floor_bps     INTEGER,                         -- optional degrade-triggered failover
    -- DVR / recording
    dvr_enabled           INTEGER NOT NULL DEFAULT 0 CHECK (dvr_enabled IN (0,1)),
    dvr_window_s          INTEGER NOT NULL DEFAULT 7200,
    record_enabled        INTEGER NOT NULL DEFAULT 0 CHECK (record_enabled IN (0,1)),
    record_format         TEXT NOT NULL DEFAULT 'fmp4' CHECK (record_format IN ('fmp4','mkv')),
    record_rotate         TEXT NOT NULL DEFAULT 'session' CHECK (record_rotate IN ('session','hourly','size')),
    record_storage_id     TEXT REFERENCES storage_targets(id) ON DELETE SET NULL,
    record_delete_local   INTEGER NOT NULL DEFAULT 0 CHECK (record_delete_local IN (0,1)),
    -- UI
    tags                  TEXT,                            -- JSON array
    ui_position           TEXT,                            -- JSON {x,y} for node canvas
    created_at            INTEGER NOT NULL,
    updated_at            INTEGER NOT NULL,
    CHECK (backup_input_id IS NULL OR backup_input_id <> id)
);

CREATE TABLE routes (
    id           TEXT PRIMARY KEY,
    input_id     TEXT NOT NULL REFERENCES inputs(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    profile_id   TEXT REFERENCES transcode_profiles(id) ON DELETE RESTRICT,  -- NULL = passthrough
    audio_map    TEXT,                                     -- JSON (see ARCHITECTURE §3.6); NULL = all tracks as-is
    enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    ui_position  TEXT,
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);
CREATE INDEX idx_routes_input ON routes(input_id);

CREATE TABLE outputs (
    id                TEXT PRIMARY KEY,
    route_id          TEXT NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
    rendition         TEXT,                                -- ladder rung name; NULL = all/only
    name              TEXT NOT NULL,
    mode              TEXT NOT NULL CHECK (mode IN ('push','pull')),
    protocol          TEXT NOT NULL CHECK (protocol IN ('rtmp','rtmps','srt','rtsp','rtsps','hls','llhls','whep','whip')),
    url               TEXT,                                -- push target (without secret part)
    stream_key_enc    BLOB,                                -- CDN key, encrypted
    key_id            TEXT,
    srt_mode          TEXT CHECK (srt_mode IN ('caller','listener','rendezvous')),
    srt_passphrase_enc BLOB,
    access            TEXT NOT NULL DEFAULT 'token' CHECK (access IN ('public','token')),  -- pull outputs
    enabled           INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    reconnect_max_s   INTEGER NOT NULL DEFAULT 30,
    ui_position       TEXT,
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL
);
CREATE INDEX idx_outputs_route ON outputs(route_id);

CREATE TABLE embed_players (
    id            TEXT PRIMARY KEY,
    output_id     TEXT NOT NULL REFERENCES outputs(id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    tech          TEXT NOT NULL DEFAULT 'auto' CHECK (tech IN ('auto','whep','llhls','hls')),
    branding      TEXT,                                    -- JSON: logo_url, accent, poster, title, watermark pos
    allowed_origins TEXT,                                  -- JSON array; NULL = any
    require_token INTEGER NOT NULL DEFAULT 1 CHECK (require_token IN (0,1)),
    autoplay      INTEGER NOT NULL DEFAULT 1 CHECK (autoplay IN (0,1)),
    muted         INTEGER NOT NULL DEFAULT 1 CHECK (muted IN (0,1)),
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

-- ───────────────────────────── recording / DVR / clips ─────────────────────────────

CREATE TABLE recording_schedules (
    id          TEXT PRIMARY KEY,
    input_id    TEXT NOT NULL REFERENCES inputs(id) ON DELETE CASCADE,
    cron        TEXT,                                      -- either cron+duration_s ...
    duration_s  INTEGER,
    starts_at   INTEGER,                                   -- ... or a one-off window
    ends_at     INTEGER,
    timezone    TEXT NOT NULL DEFAULT 'UTC',
    enabled     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    created_at  INTEGER NOT NULL
);

CREATE TABLE recordings (
    id           TEXT PRIMARY KEY,
    node_id      TEXT,
    input_id     TEXT REFERENCES inputs(id) ON DELETE SET NULL,
    schedule_id  TEXT REFERENCES recording_schedules(id) ON DELETE SET NULL,
    trigger      TEXT NOT NULL CHECK (trigger IN ('continuous','schedule','manual','api')),
    status       TEXT NOT NULL CHECK (status IN ('recording','finalizing','complete','failed')),
    format       TEXT NOT NULL,
    started_at   INTEGER NOT NULL,
    ended_at     INTEGER,
    duration_ms  INTEGER,
    bytes        INTEGER NOT NULL DEFAULT 0,
    error        TEXT
);
CREATE INDEX idx_recordings_input ON recordings(input_id, started_at);

CREATE TABLE recording_files (
    id            TEXT PRIMARY KEY,
    recording_id  TEXT NOT NULL REFERENCES recordings(id) ON DELETE CASCADE,
    seq           INTEGER NOT NULL,
    local_path    TEXT,                                    -- NULL after local deletion
    storage_id    TEXT REFERENCES storage_targets(id) ON DELETE SET NULL,
    object_key    TEXT,
    start_at      INTEGER NOT NULL,
    duration_ms   INTEGER NOT NULL,
    bytes         INTEGER NOT NULL,
    sha256        TEXT,
    UNIQUE (recording_id, seq)
);

CREATE TABLE clips (
    id            TEXT PRIMARY KEY,
    input_id      TEXT REFERENCES inputs(id) ON DELETE SET NULL,
    requested_by  TEXT,                                    -- user id or api key id
    seconds       INTEGER NOT NULL CHECK (seconds > 0 AND seconds <= 3600),
    end_offset_s  INTEGER NOT NULL DEFAULT 0,
    precise       INTEGER NOT NULL DEFAULT 0 CHECK (precise IN (0,1)),
    destination   TEXT NOT NULL DEFAULT 'local' CHECK (destination IN ('local','s3','both')),
    status        TEXT NOT NULL CHECK (status IN ('pending','processing','ready','failed')),
    range_start_at INTEGER,                                -- actual wallclock range after keyframe snapping
    range_end_at   INTEGER,
    local_path    TEXT,
    storage_id    TEXT REFERENCES storage_targets(id) ON DELETE SET NULL,
    object_key    TEXT,
    bytes         INTEGER,
    error         TEXT,
    created_at    INTEGER NOT NULL,
    completed_at  INTEGER
);
CREATE INDEX idx_clips_input ON clips(input_id, created_at);

-- Durable S3 upload queue (recordings and clips)
CREATE TABLE upload_jobs (
    id              TEXT PRIMARY KEY,
    storage_id      TEXT NOT NULL REFERENCES storage_targets(id) ON DELETE CASCADE,
    subject_type    TEXT NOT NULL CHECK (subject_type IN ('recording_file','clip')),
    subject_id      TEXT NOT NULL,
    local_path      TEXT NOT NULL,
    object_key      TEXT NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('queued','uploading','done','failed')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    multipart_id    TEXT,                                  -- resume interrupted multipart uploads
    next_attempt_at INTEGER NOT NULL,
    error           TEXT,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);
CREATE INDEX idx_upload_jobs_due ON upload_jobs(status, next_attempt_at);

-- ───────────────────────────── events & alerting ─────────────────────────────

CREATE TABLE events (
    id          TEXT PRIMARY KEY,
    node_id     TEXT,
    type        TEXT NOT NULL,                             -- stream.started, destination.failed, ...
    severity    TEXT NOT NULL CHECK (severity IN ('info','warning','critical')),
    entity_type TEXT,
    entity_id   TEXT,
    payload     TEXT NOT NULL,                             -- JSON
    created_at  INTEGER NOT NULL
);
CREATE INDEX idx_events_type_created ON events(type, created_at);
CREATE INDEX idx_events_entity ON events(entity_type, entity_id, created_at);

CREATE TABLE alert_channels (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    kind        TEXT NOT NULL CHECK (kind IN ('webhook','discord','slack','telegram','email')),
    config      TEXT NOT NULL,                             -- JSON non-secret: url, chat_id, to[], smtp host
    secret_enc  BLOB,                                      -- webhook HMAC secret, bot token, SMTP password
    key_id      TEXT,
    enabled     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);

CREATE TABLE alert_rules (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    event_types  TEXT NOT NULL,                            -- JSON array, supports 'stream.*'
    filter       TEXT,                                     -- JSON: input_ids, tags, min_severity
    params       TEXT,                                     -- JSON: e.g. bitrate_drop {pct:50, for_s:10}
    cooldown_s   INTEGER NOT NULL DEFAULT 300,
    enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

CREATE TABLE alert_rule_channels (
    rule_id    TEXT NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES alert_channels(id) ON DELETE CASCADE,
    PRIMARY KEY (rule_id, channel_id)
);

-- Transactional outbox for notifications
CREATE TABLE event_deliveries (
    id              TEXT PRIMARY KEY,
    event_id        TEXT NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    rule_id         TEXT REFERENCES alert_rules(id) ON DELETE SET NULL,
    channel_id      TEXT NOT NULL REFERENCES alert_channels(id) ON DELETE CASCADE,
    status          TEXT NOT NULL CHECK (status IN ('pending','sent','failed','dead')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at INTEGER NOT NULL,
    response_code   INTEGER,
    error           TEXT,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);
CREATE INDEX idx_deliveries_due ON event_deliveries(status, next_attempt_at);

-- ───────────────────────────── settings ─────────────────────────────

CREATE TABLE settings (
    key         TEXT PRIMARY KEY,                          -- e.g. public_host, webrtc.nat_ip, dvr.disk_cap_bytes
    value       TEXT NOT NULL,                             -- JSON
    updated_at  INTEGER NOT NULL
);

-- +goose Down
DROP TABLE settings;
DROP TABLE event_deliveries;
DROP TABLE alert_rule_channels;
DROP TABLE alert_rules;
DROP TABLE alert_channels;
DROP TABLE events;
DROP TABLE upload_jobs;
DROP TABLE clips;
DROP TABLE recording_files;
DROP TABLE recordings;
DROP TABLE recording_schedules;
DROP TABLE embed_players;
DROP TABLE outputs;
DROP TABLE routes;
DROP TABLE inputs;
DROP TABLE profile_renditions;
DROP TABLE transcode_profiles;
DROP TABLE slate_renditions;
DROP TABLE slates;
DROP TABLE storage_targets;
DROP TABLE audit_log;
DROP TABLE api_keys;
DROP TABLE refresh_tokens;
DROP TABLE users;
