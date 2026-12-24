-- +goose Up
-- Timelapses: an output-like node on a route that saves a still from the source on an interval,
-- and exports a range of stills as a video (or a zip of images).
CREATE TABLE timelapses (
    id          TEXT PRIMARY KEY,
    route_id    TEXT NOT NULL REFERENCES routes(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    enabled     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    interval_s  INTEGER NOT NULL DEFAULT 60 CHECK (interval_s BETWEEN 1 AND 86400),
    format      TEXT NOT NULL DEFAULT 'jpeg' CHECK (format IN ('jpeg','png','webp')),
    quality     INTEGER NOT NULL DEFAULT 85 CHECK (quality BETWEEN 1 AND 100),
    width       INTEGER NOT NULL DEFAULT 0,               -- 0 = source width
    start_at    INTEGER,                                  -- optional capture window (unix ms)
    end_at      INTEGER,
    day_start   TEXT,                                     -- optional daily hours, "HH:MM" in timezone
    day_end     TEXT,
    timezone    TEXT NOT NULL DEFAULT 'UTC',
    keep_days   INTEGER NOT NULL DEFAULT 0,               -- 0 = keep every frame
    ui_position TEXT,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);
CREATE INDEX idx_timelapses_route ON timelapses(route_id);

CREATE TABLE timelapse_frames (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    timelapse_id TEXT NOT NULL REFERENCES timelapses(id) ON DELETE CASCADE,
    captured_at  INTEGER NOT NULL,
    path         TEXT NOT NULL,                           -- relative to the timelapse's folder
    bytes        INTEGER NOT NULL,
    width        INTEGER NOT NULL,
    height       INTEGER NOT NULL
);
CREATE INDEX idx_timelapse_frames ON timelapse_frames(timelapse_id, captured_at);

CREATE TABLE timelapse_exports (
    id           TEXT PRIMARY KEY,
    timelapse_id TEXT NOT NULL REFERENCES timelapses(id) ON DELETE CASCADE,
    settings     TEXT NOT NULL,                           -- JSON export request
    status       TEXT NOT NULL CHECK (status IN ('pending','processing','ready','failed')),
    progress     REAL NOT NULL DEFAULT 0,
    frames       INTEGER NOT NULL DEFAULT 0,
    duration_s   REAL NOT NULL DEFAULT 0,
    local_path   TEXT,
    storage_id   TEXT REFERENCES storage_targets(id) ON DELETE SET NULL,
    object_key   TEXT,
    bytes        INTEGER,
    error        TEXT,
    created_at   INTEGER NOT NULL,
    completed_at INTEGER
);
CREATE INDEX idx_timelapse_exports ON timelapse_exports(timelapse_id, created_at);

-- Let exports use the durable upload queue.
CREATE TABLE upload_jobs_new (
    id              TEXT PRIMARY KEY,
    storage_id      TEXT NOT NULL REFERENCES storage_targets(id) ON DELETE CASCADE,
    subject_type    TEXT NOT NULL CHECK (subject_type IN ('recording_file','clip','timelapse_export')),
    subject_id      TEXT NOT NULL,
    local_path      TEXT NOT NULL,
    object_key      TEXT NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('queued','uploading','done','failed')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    multipart_id    TEXT,
    next_attempt_at INTEGER NOT NULL,
    error           TEXT,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL
);
INSERT INTO upload_jobs_new SELECT * FROM upload_jobs;
DROP TABLE upload_jobs;
ALTER TABLE upload_jobs_new RENAME TO upload_jobs;
CREATE INDEX idx_upload_jobs_due ON upload_jobs(status, next_attempt_at);

-- +goose Down
DROP TABLE timelapse_exports;
DROP TABLE timelapse_frames;
DROP TABLE timelapses;
