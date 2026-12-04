-- Sending an agreement and having it signed: what sending freezes, where each signer
-- stands, what they filled in, the sealed copy, signers' links and sessions (stored as
-- hashes), and the queue of mail an agreement sends.

-- +goose Up
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS sent_at timestamp with time zone;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS sent_by text DEFAULT ''::text NOT NULL;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS sent_by_user bigint DEFAULT 0 NOT NULL;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS sent_org text DEFAULT ''::text NOT NULL;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS expires_at timestamp with time zone;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS subject text DEFAULT ''::text NOT NULL;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS message text DEFAULT ''::text NOT NULL;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS sealed_hash text DEFAULT ''::text NOT NULL;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS seal_problem text DEFAULT ''::text NOT NULL;
ALTER TABLE agreements ADD COLUMN IF NOT EXISTS completed_at timestamp with time zone;

ALTER TABLE agreement_recipients ADD COLUMN IF NOT EXISTS sent_name text DEFAULT ''::text NOT NULL;
ALTER TABLE agreement_recipients ADD COLUMN IF NOT EXISTS sent_email text DEFAULT ''::text NOT NULL;
ALTER TABLE agreement_recipients ADD COLUMN IF NOT EXISTS status text DEFAULT ''::text NOT NULL;
ALTER TABLE agreement_recipients ADD COLUMN IF NOT EXISTS signed_at timestamp with time zone;
ALTER TABLE agreement_recipients ADD COLUMN IF NOT EXISTS typed_name text DEFAULT ''::text NOT NULL;
ALTER TABLE agreement_recipients ADD COLUMN IF NOT EXISTS signed_via text DEFAULT ''::text NOT NULL;
ALTER TABLE agreement_recipients ADD COLUMN IF NOT EXISTS decline_reason text DEFAULT ''::text NOT NULL;
ALTER TABLE agreement_recipients ADD COLUMN IF NOT EXISTS erased boolean DEFAULT false NOT NULL;

ALTER TABLE agreement_fields ADD COLUMN IF NOT EXISTS label text DEFAULT ''::text NOT NULL;
ALTER TABLE agreement_fields ADD COLUMN IF NOT EXISTS value text DEFAULT ''::text NOT NULL;

CREATE TABLE IF NOT EXISTS agreement_sealeds (
    agreement_id bigint PRIMARY KEY,
    org_id bigint NOT NULL,
    data bytea DEFAULT '\x'::bytea NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agreement_sealeds_org_id ON agreement_sealeds USING btree (org_id);

CREATE TABLE IF NOT EXISTS signer_links (
    id bigserial PRIMARY KEY,
    org_id bigint NOT NULL,
    agreement_id bigint NOT NULL,
    recipient_id bigint NOT NULL,
    token_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    codes bigint DEFAULT 0 NOT NULL,
    codes_on text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone
);
CREATE INDEX IF NOT EXISTS idx_signer_links_org_id ON signer_links USING btree (org_id);
CREATE INDEX IF NOT EXISTS idx_signer_links_agreement_id ON signer_links USING btree (agreement_id);
CREATE INDEX IF NOT EXISTS idx_signer_links_recipient_id ON signer_links USING btree (recipient_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_signer_links_token_hash ON signer_links USING btree (token_hash);

CREATE TABLE IF NOT EXISTS signer_sessions (
    id bigserial PRIMARY KEY,
    org_id bigint NOT NULL,
    link_id bigint NOT NULL,
    token_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    proven boolean DEFAULT false NOT NULL,
    code_hash text DEFAULT ''::text NOT NULL,
    code_expires timestamp with time zone,
    code_tries bigint DEFAULT 0 NOT NULL,
    code_sent_at timestamp with time zone,
    opened boolean DEFAULT false NOT NULL,
    downloaded boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone
);
CREATE INDEX IF NOT EXISTS idx_signer_sessions_org_id ON signer_sessions USING btree (org_id);
CREATE INDEX IF NOT EXISTS idx_signer_sessions_link_id ON signer_sessions USING btree (link_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_signer_sessions_token_hash ON signer_sessions USING btree (token_hash);

CREATE TABLE IF NOT EXISTS agreement_mails (
    id bigserial PRIMARY KEY,
    org_id bigint NOT NULL,
    agreement_id bigint NOT NULL,
    recipient_id bigint DEFAULT 0 NOT NULL,
    kind text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'queued'::text NOT NULL,
    tries bigint DEFAULT 0 NOT NULL,
    next_at timestamp with time zone NOT NULL,
    error text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone,
    sent_at timestamp with time zone
);
CREATE INDEX IF NOT EXISTS idx_agreement_mails_org_id ON agreement_mails USING btree (org_id);
CREATE INDEX IF NOT EXISTS idx_agreement_mails_agreement_id ON agreement_mails USING btree (agreement_id);
CREATE INDEX IF NOT EXISTS idx_agreement_mails_recipient_id ON agreement_mails USING btree (recipient_id);
CREATE INDEX IF NOT EXISTS idx_agreement_mails_status ON agreement_mails USING btree (status);

-- +goose Down
DROP TABLE IF EXISTS agreement_mails;
DROP TABLE IF EXISTS signer_sessions;
DROP TABLE IF EXISTS signer_links;
DROP TABLE IF EXISTS agreement_sealeds;
ALTER TABLE agreement_fields DROP COLUMN IF EXISTS value;
ALTER TABLE agreement_fields DROP COLUMN IF EXISTS label;
ALTER TABLE agreement_recipients DROP COLUMN IF EXISTS erased;
ALTER TABLE agreement_recipients DROP COLUMN IF EXISTS decline_reason;
ALTER TABLE agreement_recipients DROP COLUMN IF EXISTS signed_via;
ALTER TABLE agreement_recipients DROP COLUMN IF EXISTS typed_name;
ALTER TABLE agreement_recipients DROP COLUMN IF EXISTS signed_at;
ALTER TABLE agreement_recipients DROP COLUMN IF EXISTS status;
ALTER TABLE agreement_recipients DROP COLUMN IF EXISTS sent_email;
ALTER TABLE agreement_recipients DROP COLUMN IF EXISTS sent_name;
ALTER TABLE agreements DROP COLUMN IF EXISTS completed_at;
ALTER TABLE agreements DROP COLUMN IF EXISTS seal_problem;
ALTER TABLE agreements DROP COLUMN IF EXISTS sealed_hash;
ALTER TABLE agreements DROP COLUMN IF EXISTS message;
ALTER TABLE agreements DROP COLUMN IF EXISTS subject;
ALTER TABLE agreements DROP COLUMN IF EXISTS expires_at;
ALTER TABLE agreements DROP COLUMN IF EXISTS sent_org;
ALTER TABLE agreements DROP COLUMN IF EXISTS sent_by_user;
ALTER TABLE agreements DROP COLUMN IF EXISTS sent_by;
ALTER TABLE agreements DROP COLUMN IF EXISTS sent_at;
