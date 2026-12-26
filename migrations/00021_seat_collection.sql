-- How Stripe's collection of a seat subscription is paused, as it last said: what the
-- reconcile with an organisation's standing compares against.

-- +goose Up
ALTER TABLE seat_accounts ADD COLUMN IF NOT EXISTS collection_pause text DEFAULT ''::text NOT NULL;

-- +goose Down
ALTER TABLE seat_accounts DROP COLUMN IF EXISTS collection_pause;
