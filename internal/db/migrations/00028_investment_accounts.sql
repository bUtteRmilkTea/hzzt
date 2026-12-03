-- +goose Up
-- Replaces the free-text `wrapper` column with a real entity: a securities account
-- (ID_STOCK/US_STOCK), an exchange (CRYPTO) or a funds account (MUTUAL_FUND/GLOBAL_ETF),
-- that can hold many investments, show a combined total, and be shared as a whole.
CREATE TABLE investment_accounts (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id    uuid        NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    name        text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
    kind        text        NOT NULL CHECK (kind IN ('SECURITIES', 'EXCHANGE', 'FUNDS')),
    is_shared   boolean     NOT NULL DEFAULT false,
    archived_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX investment_accounts_space_name_key ON investment_accounts (space_id, lower(name));
CREATE INDEX investment_accounts_space_idx ON investment_accounts (space_id) WHERE archived_at IS NULL;

ALTER TABLE investments ADD COLUMN account_id uuid REFERENCES investment_accounts (id);

-- Migrate every existing wrapper string into one account per (space, kind,
-- case/whitespace-insensitive name); first-seen casing becomes the account's name.
-- If the same name was used under two different kinds in one space (never happens in
-- the data this was written against, but possible in general), the later one is
-- disambiguated with its kind so the unique index above never collides.
WITH kinded AS (
    SELECT id, space_id, wrapper,
           CASE asset_type
               WHEN 'ID_STOCK'    THEN 'SECURITIES'
               WHEN 'US_STOCK'    THEN 'SECURITIES'
               WHEN 'CRYPTO'      THEN 'EXCHANGE'
               WHEN 'MUTUAL_FUND' THEN 'FUNDS'
               WHEN 'GLOBAL_ETF'  THEN 'FUNDS'
           END AS kind
    FROM investments
    WHERE wrapper IS NOT NULL AND deleted_at IS NULL
),
groups AS (
    SELECT space_id, kind, lower(wrapper) AS wrapper_key, min(wrapper) AS base_name,
           row_number() OVER (PARTITION BY space_id, lower(wrapper) ORDER BY kind) AS rn
    FROM kinded
    GROUP BY space_id, kind, lower(wrapper)
),
named AS (
    SELECT space_id, kind, wrapper_key,
           CASE WHEN rn = 1 THEN base_name ELSE base_name || ' (' || initcap(lower(kind)) || ')' END AS name
    FROM groups
),
inserted AS (
    INSERT INTO investment_accounts (space_id, name, kind)
    SELECT space_id, name, kind FROM named
    RETURNING id, space_id, kind, lower(name) AS name_key
)
UPDATE investments i
SET account_id = ins.id
FROM kinded k
JOIN named nm ON nm.space_id = k.space_id AND nm.kind = k.kind AND nm.wrapper_key = lower(k.wrapper)
JOIN inserted ins ON ins.space_id = nm.space_id AND ins.kind = nm.kind AND ins.name_key = lower(nm.name)
WHERE i.id = k.id;

DROP INDEX investments_space_wrapper_idx;
ALTER TABLE investments DROP COLUMN wrapper;

-- Re-key the existing target-allocation feature from free-text wrapper to the real
-- account; it stays per asset type (two asset types sharing one kind, e.g. ID_STOCK and
-- US_STOCK under one SECURITIES account, can still each have their own target). The
-- table was never used (0 rows before this release), so there is no data to carry over.
ALTER TABLE investment_wrapper_allocations
    DROP CONSTRAINT investment_wrapper_allocation_space_id_asset_type_wrapper_k_key,
    DROP COLUMN wrapper_key,
    DROP COLUMN label,
    ADD COLUMN account_id uuid NOT NULL REFERENCES investment_accounts (id) ON DELETE CASCADE,
    ADD CONSTRAINT investment_wrapper_allocations_space_asset_account_key UNIQUE (space_id, asset_type, account_id);

-- Account-level sharing reuses the investment_participants/investment_share_changes shape (00010), keyed by account.
CREATE TABLE investment_account_participants (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id        uuid        NOT NULL REFERENCES investment_accounts (id) ON DELETE CASCADE,
    role              text        NOT NULL CHECK (role IN ('OWNER', 'PARTICIPANT')),
    -- Null for name-only participants and for invitations not accepted yet.
    user_id           uuid        REFERENCES users (id),
    display_name      text        NOT NULL CHECK (char_length(display_name) BETWEEN 1 AND 60),
    email             citext,
    share_bps         integer     NOT NULL CHECK (share_bps BETWEEN 1 AND 10000),
    status            text        NOT NULL CHECK (status IN ('ACTIVE', 'INVITED', 'DECLINED', 'REMOVED')),
    -- The participant's own space that counts their share once they accepted.
    attached_space_id uuid        REFERENCES spaces (id),
    invited_at        timestamptz NOT NULL DEFAULT now(),
    responded_at      timestamptz
);

CREATE UNIQUE INDEX investment_account_participants_user_key
    ON investment_account_participants (account_id, user_id) WHERE user_id IS NOT NULL;
CREATE INDEX investment_account_participants_account_idx ON investment_account_participants (account_id) WHERE status <> 'REMOVED';
CREATE INDEX investment_account_participants_email_idx ON investment_account_participants (lower(email::text)) WHERE status = 'INVITED';
CREATE INDEX investment_account_participants_attached_idx ON investment_account_participants (attached_space_id) WHERE attached_space_id IS NOT NULL;

-- Audit trail of every change to an account's sharing arrangement.
CREATE TABLE investment_account_share_changes (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id    uuid        NOT NULL REFERENCES investment_accounts (id) ON DELETE CASCADE,
    changed_by_id uuid        NOT NULL REFERENCES users (id),
    before        jsonb       NOT NULL,
    after         jsonb       NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX investment_account_share_changes_account_idx ON investment_account_share_changes (account_id, created_at DESC);

-- +goose Down
DROP TABLE investment_account_share_changes;
DROP TABLE investment_account_participants;
ALTER TABLE investment_wrapper_allocations
    DROP CONSTRAINT investment_wrapper_allocations_space_asset_account_key,
    DROP COLUMN account_id,
    ADD COLUMN wrapper_key text,
    ADD COLUMN label text;
ALTER TABLE investments ADD COLUMN wrapper text CHECK (wrapper IS NULL OR char_length(wrapper) BETWEEN 1 AND 60);
UPDATE investments i SET wrapper = a.name FROM investment_accounts a WHERE a.id = i.account_id;
CREATE INDEX investments_space_wrapper_idx ON investments (space_id, asset_type, lower(wrapper)) WHERE deleted_at IS NULL;
ALTER TABLE investments DROP COLUMN account_id;
DROP TABLE investment_accounts;
