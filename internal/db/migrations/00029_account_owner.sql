-- +goose Up
-- investment_accounts (00028) needs a creator, the same way wallets and investments
-- have one, so sharing can be restricted to the account's actual owner (OWNER_ONLY),
-- not just any member of the space.
ALTER TABLE investment_accounts ADD COLUMN created_by_id uuid REFERENCES users (id);

-- Backfill from the earliest holding already grouped into the account by the 00028 migration.
UPDATE investment_accounts a SET created_by_id = h.created_by_id
FROM (
    SELECT DISTINCT ON (account_id) account_id, created_by_id
    FROM investments
    WHERE account_id IS NOT NULL
    ORDER BY account_id, created_at
) h
WHERE h.account_id = a.id AND a.created_by_id IS NULL;

-- Any account with no holdings yet falls back to its space's creator.
UPDATE investment_accounts a SET created_by_id = s.created_by_id
FROM spaces s
WHERE s.id = a.space_id AND a.created_by_id IS NULL;

ALTER TABLE investment_accounts ALTER COLUMN created_by_id SET NOT NULL;

-- +goose Down
ALTER TABLE investment_accounts DROP COLUMN created_by_id;
