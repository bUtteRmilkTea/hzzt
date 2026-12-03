-- name: ListWrapperAllocations :many
SELECT * FROM investment_wrapper_allocations WHERE space_id = $1 ORDER BY asset_type, account_id;

-- name: GetWrapperAllocation :one
SELECT * FROM investment_wrapper_allocations WHERE space_id = $1 AND asset_type = $2 AND account_id = $3;

-- name: LockWrapperCategory :exec
-- Serialises edits of one asset type's percentages in a space until the transaction ends (also when
-- there are no rows yet to lock).
SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0));

-- name: SumWrapperAllocations :one
-- Basis points already assigned in an asset type, leaving one account out.
SELECT COALESCE(sum(pct_bps), 0)::int AS assigned_bps FROM investment_wrapper_allocations
WHERE space_id = $1 AND asset_type = $2 AND account_id <> $3;

-- name: UpsertWrapperAllocation :one
INSERT INTO investment_wrapper_allocations (space_id, asset_type, account_id, pct_bps, updated_by_id)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (space_id, asset_type, account_id)
DO UPDATE SET pct_bps = EXCLUDED.pct_bps, updated_by_id = EXCLUDED.updated_by_id, updated_at = now()
RETURNING *;

-- name: DeleteWrapperAllocation :execrows
DELETE FROM investment_wrapper_allocations WHERE space_id = $1 AND asset_type = $2 AND account_id = $3;
