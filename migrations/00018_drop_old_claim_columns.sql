-- Campaign mail and agent runs are drover jobs: nothing has read
-- campaign_recipients.claimed_at or agent_runs.lease_until since, and the release
-- before this one never wrote them, so a rollback to it is unaffected. Dropping
-- claimed_at takes idx_recipients_status_claimed with it.

-- +goose Up
ALTER TABLE campaign_recipients DROP COLUMN IF EXISTS claimed_at;
ALTER TABLE agent_runs DROP COLUMN IF EXISTS lease_until;

-- +goose Down
SELECT 1;
