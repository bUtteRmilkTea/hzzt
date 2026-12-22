-- name: CreateManualAsset :one
INSERT INTO manual_assets (space_id, kind, name, icon, currency, current_value, cost_basis, counterparty_name, due_date,
                           note, created_by_id)
-- a fixed asset starts at a gain of 0: it cost what it is worth when it is added
VALUES ($1, $2, $3, $4, $5, $6, CASE WHEN $2::text = 'FIXED_ASSET' THEN $6::numeric ELSE 0 END, sqlc.narg('counterparty_name'), sqlc.narg('due_date'),
        sqlc.narg('note'), $7)
RETURNING *;

-- name: GetManualAsset :one
SELECT * FROM manual_assets WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL;

-- name: GetManualAssetForUpdate :one
SELECT * FROM manual_assets WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL FOR UPDATE;

-- name: GetManualAssetAnyForUpdate :one
-- Including a soft-deleted asset (to reverse a settlement of a deleted asset).
SELECT * FROM manual_assets WHERE id = $1 AND space_id = $2 FOR UPDATE;

-- name: ListManualAssets :many
SELECT * FROM manual_assets
WHERE space_id = $1 AND deleted_at IS NULL
  AND (sqlc.narg('kind')::text IS NULL OR kind = sqlc.narg('kind')::text)
ORDER BY kind, created_at, id;

-- name: UpdateManualAsset :one
-- Full replacement of the editable columns: the service computes the final values.
UPDATE manual_assets SET
    name = $3, icon = $4, currency = $5, current_value = $6,
    counterparty_name = sqlc.narg('counterparty_name'), due_date = sqlc.narg('due_date'),
    note = sqlc.narg('note'),
    updated_at = now()
WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL
RETURNING *;

-- name: SetManualAssetValue :exec
UPDATE manual_assets SET current_value = $2, updated_at = now() WHERE id = $1;

-- name: SoftDeleteManualAsset :execrows
UPDATE manual_assets SET deleted_at = now(), updated_at = now() WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL;

-- name: InsertValueChange :exec
INSERT INTO manual_asset_value_changes (asset_id, previous_value, new_value, reason, transaction_id, asset_transaction_id)
VALUES ($1, $2, $3, $4, sqlc.narg('transaction_id'), sqlc.narg('asset_transaction_id'));

-- name: ListValueChanges :many
SELECT * FROM manual_asset_value_changes WHERE asset_id = $1 ORDER BY changed_at DESC, id DESC;

-- name: GetValueChange :one
SELECT * FROM manual_asset_value_changes WHERE id = $1 AND asset_id = $2;

-- name: NewestValueChange :one
SELECT * FROM manual_asset_value_changes WHERE asset_id = $1 ORDER BY changed_at DESC, id DESC LIMIT 1;

-- name: DeleteValueChange :exec
DELETE FROM manual_asset_value_changes WHERE id = $1 AND asset_id = $2;

-- name: ManualAssetHasSettlements :one
SELECT EXISTS (SELECT 1 FROM transactions WHERE manual_asset_id = $1);

-- name: SetManualAssetValueAndCost :exec
UPDATE manual_assets SET current_value = $2, cost_basis = $3, updated_at = now() WHERE id = $1;

-- name: InsertAssetTransaction :one
INSERT INTO manual_asset_transactions (asset_id, kind, occurred_on, amount, value_sold, cost_removed, realized_gain, note, created_by_id)
VALUES ($1, $2, $3, $4, sqlc.narg('value_sold'), sqlc.narg('cost_removed'), sqlc.narg('realized_gain'), sqlc.narg('note'), $5)
RETURNING *;

-- name: ListAssetTransactions :many
SELECT * FROM manual_asset_transactions WHERE asset_id = $1 ORDER BY occurred_on DESC, created_at DESC, id DESC;

-- name: GetAssetTransaction :one
SELECT * FROM manual_asset_transactions WHERE id = $1 AND asset_id = $2;

-- name: DeleteAssetTransaction :exec
DELETE FROM manual_asset_transactions WHERE id = $1 AND asset_id = $2;

-- name: DeleteValueChangeOfAssetTransaction :exec
DELETE FROM manual_asset_value_changes WHERE asset_transaction_id = $1 AND asset_id = $2;

-- name: SumRealizedGains :many
-- The realised gain of the sales of each fixed asset of a space (assets without a sale are absent).
SELECT t.asset_id, sum(t.realized_gain)::numeric AS realized_gain
FROM manual_asset_transactions t
JOIN manual_assets a ON a.id = t.asset_id
WHERE a.space_id = $1 AND a.deleted_at IS NULL AND t.kind = 'SELL'
GROUP BY t.asset_id;

-- name: ListReceivableLenders :many
-- The wallet each receivable was lent from (its RECEIVABLE_LENT transaction).
SELECT t.manual_asset_id AS asset_id, w.id AS wallet_id, w.name AS wallet_name, w.icon AS wallet_icon
FROM transactions t
JOIN wallets w ON w.id = t.wallet_id
WHERE t.space_id = $1 AND t.system_key = 'RECEIVABLE_LENT' AND t.manual_asset_id IS NOT NULL;
