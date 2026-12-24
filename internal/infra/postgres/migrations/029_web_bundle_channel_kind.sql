-- +goose Up
-- What a channel is for: "release" or "test". Empty means that nobody ever set
-- it: "live" is then a release channel and any other a test channel. A test
-- channel can't be open to everyone signed in, so channels that already are
-- become release channels.
ALTER TABLE web_bundle_visibility ADD COLUMN kind TEXT NOT NULL DEFAULT '';
UPDATE web_bundle_visibility SET kind = 'release'
WHERE visibility = 'signed_in' AND revision = (SELECT MAX(m.revision) FROM web_bundle_visibility m
  WHERE m.project_id = web_bundle_visibility.project_id AND m.app_id = web_bundle_visibility.app_id
  AND m.channel = web_bundle_visibility.channel);

-- +goose Down
ALTER TABLE web_bundle_visibility DROP COLUMN kind;
