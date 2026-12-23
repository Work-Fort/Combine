-- +goose Up
-- The body each webhook gets: legacy (Combine's own payload) or standard
-- (Standard Webhooks). Existing webhooks keep the legacy payload.
ALTER TABLE webhooks ADD COLUMN format TEXT NOT NULL DEFAULT 'legacy';

-- +goose Down
ALTER TABLE webhooks DROP COLUMN format;
