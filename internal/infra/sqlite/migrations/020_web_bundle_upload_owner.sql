-- +goose Up
-- Who began an upload and, if they named one, the owner it is for. A receipt
-- keeps both. Rows from before this migration have no caller, so nobody can
-- continue those uploads.
ALTER TABLE web_bundle_uploads ADD COLUMN caller TEXT;
ALTER TABLE web_bundle_uploads ADD COLUMN owner_kind TEXT;
ALTER TABLE web_bundle_uploads ADD COLUMN owner_id TEXT;
ALTER TABLE web_bundle_receipts ADD COLUMN caller TEXT;
ALTER TABLE web_bundle_receipts ADD COLUMN owner_kind TEXT;
ALTER TABLE web_bundle_receipts ADD COLUMN owner_id TEXT;

-- +goose Down
ALTER TABLE web_bundle_receipts DROP COLUMN owner_id;
ALTER TABLE web_bundle_receipts DROP COLUMN owner_kind;
ALTER TABLE web_bundle_receipts DROP COLUMN caller;
ALTER TABLE web_bundle_uploads DROP COLUMN owner_id;
ALTER TABLE web_bundle_uploads DROP COLUMN owner_kind;
ALTER TABLE web_bundle_uploads DROP COLUMN caller;
