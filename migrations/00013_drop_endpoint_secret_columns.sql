-- An endpoint's secrets have been its endpoint_keys since 00010; 00011 emptied these
-- columns, and the release before this one never wrote them.

-- +goose Up
ALTER TABLE webhook_endpoints DROP COLUMN IF EXISTS secret, DROP COLUMN IF EXISTS previous_secret, DROP COLUMN IF EXISTS previous_until;

-- +goose Down
SELECT 1;
