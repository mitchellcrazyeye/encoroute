-- +goose Up
-- Media library: uploaded video and audio files, prepared once on upload so file inputs play
-- them without encoding (migration 4, in Go, added the 'file' input mode).
CREATE TABLE media_items (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    kind          TEXT NOT NULL CHECK (kind IN ('video','audio')),
    status        TEXT NOT NULL DEFAULT 'processing' CHECK (status IN ('processing','ready','failed')),
    error         TEXT,
    original_name TEXT NOT NULL,
    original_bytes INTEGER NOT NULL DEFAULT 0,
    level         TEXT NOT NULL DEFAULT 'original' CHECK (level IN ('original','normalize','background')),
    path          TEXT,                                   -- prepared file, relative to the media folder
    bytes         INTEGER NOT NULL DEFAULT 0,
    duration_ms   INTEGER NOT NULL DEFAULT 0,
    width         INTEGER NOT NULL DEFAULT 0,
    height        INTEGER NOT NULL DEFAULT 0,
    video_codec   TEXT,
    audio_codec   TEXT,
    video_converted INTEGER NOT NULL DEFAULT 0,           -- 1 when the video had to be encoded once on upload
    audio_converted INTEGER NOT NULL DEFAULT 0,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

-- A route can take its audio from another input (music under a silent camera), without encoding.
ALTER TABLE routes ADD COLUMN audio_input_id TEXT REFERENCES inputs(id) ON DELETE SET NULL;
ALTER TABLE routes ADD COLUMN audio_mode TEXT NOT NULL DEFAULT 'replace' CHECK (audio_mode IN ('replace','add'));

-- +goose Down
DROP TABLE media_items;
