-- When a signer's link last had a code mailed, whichever browser asked, so codes go a
-- minute apart from the link and not only from each browser.

-- +goose Up
ALTER TABLE signer_links ADD COLUMN IF NOT EXISTS code_sent_at timestamp with time zone;

-- +goose Down
ALTER TABLE signer_links DROP COLUMN IF EXISTS code_sent_at;
