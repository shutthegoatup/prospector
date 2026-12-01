-- Which member is working a company for an offering, for a few minutes, so Today moves
-- it down for everyone else.

-- +goose Up
CREATE TABLE IF NOT EXISTS outreach_claims (
    id bigserial PRIMARY KEY,
    org_id bigint NOT NULL,
    company_id bigint NOT NULL,
    offering_id bigint NOT NULL,
    holder text NOT NULL,
    actor text NOT NULL,
    claimed_at timestamp with time zone NOT NULL,
    expires_at timestamp with time zone NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_outreach_claims_company ON outreach_claims USING btree (org_id, company_id, offering_id);
CREATE INDEX IF NOT EXISTS idx_outreach_claims_expires_at ON outreach_claims USING btree (expires_at);

-- +goose Down
DROP TABLE IF EXISTS outreach_claims;
