-- +goose Up
-- The delivery that a redelivery sent again. NULL on first deliveries.
ALTER TABLE webhook_deliveries ADD COLUMN redelivered_from TEXT;
CREATE INDEX webhook_deliveries_redelivered_from ON webhook_deliveries (redelivered_from);

-- +goose Down
DROP INDEX webhook_deliveries_redelivered_from;
ALTER TABLE webhook_deliveries DROP COLUMN redelivered_from;
