-- name: CreateRecurringPlan :one
INSERT INTO recurring_plans (space_id, kind, name, amount, wallet_id, category_id, note, frequency, day_of_month,
                             start_date, end_date, next_due_date, is_active, created_by_id)
VALUES ($1, $2, $3, $4, $5, sqlc.narg('category_id'), sqlc.narg('note'), $6, sqlc.narg('day_of_month'),
        $7, sqlc.narg('end_date'), sqlc.narg('next_due_date'), $8, $9)
RETURNING id;

-- name: GetRecurringPlan :one
SELECT * FROM recurring_plans WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL;

-- name: GetRecurringPlanForUpdate :one
SELECT * FROM recurring_plans WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL FOR UPDATE;

-- name: UpdateRecurringPlan :exec
UPDATE recurring_plans SET
    kind = $3, name = $4, amount = $5, wallet_id = $6, category_id = sqlc.narg('category_id'), note = sqlc.narg('note'),
    frequency = $7, day_of_month = sqlc.narg('day_of_month'), start_date = $8, end_date = sqlc.narg('end_date'),
    next_due_date = sqlc.narg('next_due_date'), is_active = $9, updated_at = now()
WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL;

-- name: AdvanceRecurringPlan :exec
UPDATE recurring_plans SET next_due_date = sqlc.narg('next_due_date'), last_handled_date = $3, updated_at = now()
WHERE id = $1 AND space_id = $2;

-- name: SoftDeleteRecurringPlan :execrows
UPDATE recurring_plans SET deleted_at = now(), updated_at = now() WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL;

-- name: ListRecurringPlans :many
-- Plans with the names of the wallet and category they point at (a deleted wallet still shows, flagged).
SELECT p.*, w.name AS wallet_name, w.icon AS wallet_icon, w.currency AS wallet_currency,
       (w.deleted_at IS NOT NULL)::bool AS wallet_deleted,
       c.name AS category_name, c.icon AS category_icon
FROM recurring_plans p
JOIN wallets w ON w.id = p.wallet_id
LEFT JOIN categories c ON c.id = p.category_id
WHERE p.space_id = $1 AND p.deleted_at IS NULL AND (sqlc.narg('id')::uuid IS NULL OR p.id = sqlc.narg('id')::uuid)
ORDER BY (p.next_due_date IS NULL), p.next_due_date, p.created_at, p.id;
