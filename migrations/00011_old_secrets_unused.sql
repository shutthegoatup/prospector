-- The key sets hold every webhook secret now. A Postmark hook made before them joins
-- its set, and the endpoints' own secret columns are emptied, so nothing is left to
-- read in either; both go in a later release.

-- +goose Up
INSERT INTO hook_keys (org_id, provider, kid, hash, created_at, expires_at)
SELECT b.org_id, 'postmark', md5(random()::text), b.secret_hash, b.created_at, NULL
FROM bounce_hooks b
WHERE NOT EXISTS (SELECT 1 FROM hook_keys k WHERE k.org_id = b.org_id AND k.provider = 'postmark');
DELETE FROM bounce_hooks;

ALTER TABLE webhook_endpoints ALTER COLUMN secret SET DEFAULT ''::text;
UPDATE webhook_endpoints SET secret = '', previous_secret = '', previous_until = NULL;

-- +goose Down
ALTER TABLE webhook_endpoints ALTER COLUMN secret DROP DEFAULT;
