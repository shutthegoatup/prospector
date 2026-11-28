-- Both key sets' keys are found by when they stop working, as hook_keys' already are.

-- +goose Up
CREATE INDEX IF NOT EXISTS idx_endpoint_keys_expires_at ON endpoint_keys USING btree (expires_at);

-- +goose Down
DROP INDEX IF EXISTS idx_endpoint_keys_expires_at;
