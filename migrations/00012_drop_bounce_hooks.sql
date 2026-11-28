-- Postmark's secret has been in its key set (hook_keys) since 00011, which emptied this
-- table, and no release since reads or writes it.

-- +goose Up
DROP TABLE IF EXISTS bounce_hooks;

-- +goose Down
SELECT 1;
