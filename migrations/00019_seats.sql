-- What an organisation pays the host for its members, as Stripe last said, each try at
-- starting to pay, the host's waivers of its terms, and invoices paid outside Stripe.

-- +goose Up
CREATE TABLE IF NOT EXISTS seat_accounts (
    org_id bigint PRIMARY KEY,
    stripe_customer text DEFAULT ''::text NOT NULL,
    has_card boolean DEFAULT false NOT NULL,
    unpaid_since timestamp with time zone,
    read_only_days bigint,
    locked_days bigint,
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
    state text DEFAULT 'pending'::text NOT NULL,
    stripe_subscription text DEFAULT ''::text NOT NULL,
    quantity bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone
);
CREATE INDEX IF NOT EXISTS idx_seat_attempts_org_id ON seat_attempts USING btree (org_id);

CREATE TABLE IF NOT EXISTS seat_waivers (
    id bigserial PRIMARY KEY,
    org_id bigint NOT NULL,
    lifts bigint NOT NULL,
    until timestamp with time zone NOT NULL,
    granted_by text DEFAULT ''::text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone,
    ended_at timestamp with time zone,
    ended_by text DEFAULT ''::text NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_seat_waivers_org_id ON seat_waivers USING btree (org_id);

CREATE TABLE IF NOT EXISTS seat_payments (
    id bigserial PRIMARY KEY,
    org_id bigint NOT NULL,
    stripe_invoice text NOT NULL,
    reference text DEFAULT ''::text NOT NULL,
    recorded_by text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone
);
CREATE INDEX IF NOT EXISTS idx_seat_payments_org_id ON seat_payments USING btree (org_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_seat_payments_stripe_invoice ON seat_payments USING btree (stripe_invoice);

-- +goose Down
DROP TABLE IF EXISTS seat_payments;
DROP TABLE IF EXISTS seat_waivers;
DROP TABLE IF EXISTS seat_attempts;
DROP TABLE IF EXISTS seat_accounts;
