-- +goose Up
-- Clip desks: shareable links that let people without an account (a social team) watch an input's
-- live DVR window and cut clips from it. The key is in the link; only its hash is looked up, and an
-- encrypted copy lets the dashboard show the link again. Clips remember their title and desk.
ALTER TABLE clips ADD COLUMN title TEXT;
ALTER TABLE clips ADD COLUMN desk_id TEXT;
CREATE INDEX idx_clips_desk ON clips(desk_id, created_at);

CREATE TABLE clip_desks (
    id            TEXT PRIMARY KEY,
    input_id      TEXT NOT NULL REFERENCES inputs(id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    key_hash      TEXT NOT NULL UNIQUE,
    key_enc       BLOB NOT NULL,
    allow_archive INTEGER NOT NULL DEFAULT 0 CHECK (allow_archive IN (0,1)),
    allow_precise INTEGER NOT NULL DEFAULT 0 CHECK (allow_precise IN (0,1)),
    max_clip_s    INTEGER NOT NULL DEFAULT 180,
    expires_at    INTEGER NOT NULL DEFAULT 0,               -- 0 = until revoked
    created_by    TEXT,
    created_at    INTEGER NOT NULL,
    last_used_at  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_clip_desks_input ON clip_desks(input_id);

-- +goose Down
DROP TABLE clip_desks;
DROP INDEX idx_clips_desk;
ALTER TABLE clips DROP COLUMN desk_id;
ALTER TABLE clips DROP COLUMN title;
