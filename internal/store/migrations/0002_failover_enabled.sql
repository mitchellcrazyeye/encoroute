-- +goose Up
-- On/off switch for an input's backup and slate, so an operator can let a stream end without
-- clearing which backup and slate are chosen.
ALTER TABLE inputs ADD COLUMN failover_enabled INTEGER NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE inputs DROP COLUMN failover_enabled;
