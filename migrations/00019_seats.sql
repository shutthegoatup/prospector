-- What an organisation pays the host for its members, as Stripe last said, and each try
-- at starting to pay.

-- +goose Up
CREATE TABLE IF NOT EXISTS seat_accounts (
    org_id bigint PRIMARY KEY,
    stripe_customer text DEFAULT ''::text NOT NULL,
    has_card boolean DEFAULT false NOT NULL,
    stripe_subscription text DEFAULT ''::text NOT NULL,
    status text DEFAULT ''::text NOT NULL,
    quantity bigint DEFAULT 0 NOT NULL,
    period_end timestamp with time zone,
    cancel_at_period_end boolean DEFAULT false NOT NULL,
    members_version bigint DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone
);
CREATE INDEX IF NOT EXISTS idx_seat_accounts_stripe_subscription ON seat_accounts USING btree (stripe_subscription);

CREATE TABLE IF NOT EXISTS seat_attempts (
    id bigserial PRIMARY KEY,
    org_id bigint NOT NULL,
    stripe_subscription text DEFAULT ''::text NOT NULL,
    quantity bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone
);
CREATE INDEX IF NOT EXISTS idx_seat_attempts_org_id ON seat_attempts USING btree (org_id);

-- +goose Down
DROP TABLE IF EXISTS seat_attempts;
DROP TABLE IF EXISTS seat_accounts;
