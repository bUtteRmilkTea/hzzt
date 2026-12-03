-- name: CreateAccount :one
INSERT INTO investment_accounts (space_id, name, kind, created_by_id)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetAccount :one
SELECT * FROM investment_accounts WHERE id = $1 AND space_id = $2;

-- name: GetAccountForUpdate :one
SELECT * FROM investment_accounts WHERE id = $1 AND space_id = $2 FOR UPDATE;

-- name: GetAccountByID :one
SELECT * FROM investment_accounts WHERE id = $1;

-- name: ListAccounts :many
SELECT * FROM investment_accounts WHERE space_id = $1 ORDER BY archived_at IS NOT NULL, created_at, id;

-- name: RenameAccount :one
UPDATE investment_accounts SET name = $3, updated_at = now() WHERE id = $1 AND space_id = $2 RETURNING *;

-- name: ArchiveAccount :one
UPDATE investment_accounts SET archived_at = now(), updated_at = now() WHERE id = $1 AND space_id = $2 AND archived_at IS NULL RETURNING *;

-- name: UnarchiveAccount :one
UPDATE investment_accounts SET archived_at = NULL, updated_at = now() WHERE id = $1 AND space_id = $2 RETURNING *;

-- name: DeleteAccount :execrows
DELETE FROM investment_accounts WHERE id = $1 AND space_id = $2;

-- name: SetAccountShared :exec
UPDATE investment_accounts SET is_shared = $2, updated_at = now() WHERE id = $1;

-- name: CountInvestmentsInAccount :one
SELECT count(*)::int FROM investments WHERE account_id = $1 AND deleted_at IS NULL;

-- name: GetAccountForViewer :one
-- An account the viewer owns through this space, or that is shared with them and
-- attached to this space. Used only to tell OWNER_ONLY (403) apart from a real 404.
SELECT a.* FROM investment_accounts a
WHERE a.id = $1
  AND (
    a.space_id = $2
    OR EXISTS (
      SELECT 1 FROM investment_account_participants p
      WHERE p.account_id = a.id AND p.status = 'ACTIVE' AND p.role = 'PARTICIPANT'
        AND p.user_id = $3 AND p.attached_space_id = $2
    )
  );
