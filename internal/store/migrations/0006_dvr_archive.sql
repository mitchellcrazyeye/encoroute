-- +goose Up
-- DVR archive: footage that ages out of an input's rolling window is bundled into ~10-minute
-- MPEG-TS chunks (byte-for-byte, no encoding) and uploaded to a storage target, where it is kept
-- for dvr_archive_keep_s (0 = until deleted) and can be played back or clipped later.
ALTER TABLE inputs ADD COLUMN dvr_archive_storage_id TEXT REFERENCES storage_targets(id) ON DELETE SET NULL;
ALTER TABLE inputs ADD COLUMN dvr_archive_keep_s INTEGER NOT NULL DEFAULT 0;

CREATE TABLE dvr_archive_chunks (
    id          TEXT PRIMARY KEY,
    input_id    TEXT NOT NULL,                             -- no foreign key: footage outlives its input until it expires
    input_name  TEXT NOT NULL,
    storage_id  TEXT REFERENCES storage_targets(id) ON DELETE SET NULL,
    object_key  TEXT NOT NULL,
    status      TEXT NOT NULL CHECK (status IN ('pending','archived','failed')),
    local_dir   TEXT,                                      -- staged segments until the upload finishes
    epoch       TEXT NOT NULL,                             -- segments of one epoch share codec setup and timestamps
    start_at    INTEGER NOT NULL,
    end_at      INTEGER NOT NULL,
    bytes       INTEGER NOT NULL,
    segments    TEXT NOT NULL,                             -- JSON index: start, duration, byte offset and keyframes of each segment
    expires_at  INTEGER NOT NULL DEFAULT 0,                -- 0 = kept until deleted
    error       TEXT,
    created_at  INTEGER NOT NULL
);
CREATE INDEX idx_dvr_archive_input ON dvr_archive_chunks(input_id, start_at);
CREATE INDEX idx_dvr_archive_expiry ON dvr_archive_chunks(expires_at);

CREATE TABLE upload_jobs_new (
    id              TEXT PRIMARY KEY,
    storage_id      TEXT NOT NULL REFERENCES storage_targets(id) ON DELETE CASCADE,
    subject_type    TEXT NOT NULL CHECK (subject_type IN ('recording_file','clip','timelapse_export','dvr_chunk')),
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
DELETE FROM upload_jobs WHERE subject_type = 'dvr_chunk';
DROP TABLE dvr_archive_chunks;
ALTER TABLE inputs DROP COLUMN dvr_archive_keep_s;
ALTER TABLE inputs DROP COLUMN dvr_archive_storage_id;
