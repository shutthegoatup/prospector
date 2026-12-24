-- When an account's address was proved, by a mailed link used or the host's CLI, which
-- is what makes it count as one of the server's operators.

-- +goose Up
ALTER TABLE users ADD COLUMN IF NOT EXISTS email_proved_at timestamp with time zone;

-- +goose Down
ALTER TABLE users DROP COLUMN IF EXISTS email_proved_at;
