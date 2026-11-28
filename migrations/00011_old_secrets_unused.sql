-- The key sets hold every webhook secret now. A Postmark hook made before them joins
-- its set, and the endpoints' own secret columns are emptied, so nothing is left to
-- read in either; both go in later releases. Each step looks first, as a database made
-- after they went has neither.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF to_regclass('bounce_hooks') IS NOT NULL THEN
        INSERT INTO hook_keys (org_id, provider, kid, hash, created_at, expires_at)
        SELECT b.org_id, 'postmark', md5(random()::text), b.secret_hash, b.created_at, NULL
        FROM bounce_hooks b
        WHERE NOT EXISTS (SELECT 1 FROM hook_keys k WHERE k.org_id = b.org_id AND k.provider = 'postmark');
        DELETE FROM bounce_hooks;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'webhook_endpoints' AND column_name = 'previous_secret') THEN
        ALTER TABLE webhook_endpoints ALTER COLUMN secret SET DEFAULT ''::text;
        UPDATE webhook_endpoints SET secret = '', previous_secret = '', previous_until = NULL;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
