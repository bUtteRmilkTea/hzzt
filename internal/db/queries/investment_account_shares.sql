-- name: ListLiveAccountParticipants :many
-- Non-removed participants, owner first, then in invitation order (a stable order the allocation relies on).
SELECT * FROM investment_account_participants
WHERE account_id = $1 AND status <> 'REMOVED'
ORDER BY (role = 'OWNER') DESC, invited_at, id;

-- name: ListLiveAccountParticipantsForAccounts :many
-- Batched form of ListLiveAccountParticipants, for valuing many investments' effective shares at once.
SELECT * FROM investment_account_participants
WHERE account_id = ANY($1::uuid[]) AND status <> 'REMOVED'
ORDER BY account_id, (role = 'OWNER') DESC, invited_at, id;

-- name: InsertAccountParticipant :one
INSERT INTO investment_account_participants (account_id, role, user_id, display_name, email, share_bps, status, invited_at)
VALUES ($1, $2, sqlc.narg('user_id'), $3, sqlc.narg('email'), $4, $5, $6)
RETURNING *;

-- name: UpdateAccountParticipantShare :exec
UPDATE investment_account_participants SET display_name = $2, share_bps = $3 WHERE id = $1;

-- name: RemoveAccountParticipant :exec
-- Removing frees the user slot (so the person can be invited again) and detaches the space.
UPDATE investment_account_participants SET
    status = 'REMOVED', user_id = NULL, attached_space_id = NULL, responded_at = now()
WHERE id = $1;

-- name: AcceptAccountInvitation :one
UPDATE investment_account_participants SET
    status = 'ACTIVE', user_id = $2, attached_space_id = $3, responded_at = now()
WHERE id = $1 AND status = 'INVITED'
RETURNING *;

-- name: DeclineAccountInvitation :one
UPDATE investment_account_participants SET status = 'DECLINED', responded_at = now()
WHERE id = $1 AND status = 'INVITED'
RETURNING *;

-- name: LeaveSharedAccount :one
-- The share stays allocated but becomes a name-only participant.
UPDATE investment_account_participants SET
    user_id = NULL, email = NULL, attached_space_id = NULL, status = 'ACTIVE', responded_at = now()
WHERE id = $1 AND role = 'PARTICIPANT' AND status = 'ACTIVE'
RETURNING *;

-- name: InsertAccountShareChange :exec
INSERT INTO investment_account_share_changes (account_id, changed_by_id, before, after) VALUES ($1, $2, $3, $4);

-- name: ListAccountShareChanges :many
SELECT * FROM investment_account_share_changes WHERE account_id = $1 ORDER BY created_at DESC, id DESC;

-- name: ListInvitationsForUserAccounts :many
-- Pending invitations addressed to the user's id or (case-insensitive) account email.
SELECT p.*, a.name AS account_name, a.kind AS account_kind, o.display_name AS owner_name
FROM investment_account_participants p
JOIN investment_accounts a ON a.id = p.account_id
JOIN investment_account_participants o ON o.account_id = p.account_id AND o.role = 'OWNER' AND o.status <> 'REMOVED'
WHERE p.status = 'INVITED'
  AND (p.user_id = $1 OR lower(p.email::text) = lower($2::text))
ORDER BY p.invited_at DESC, p.id;

-- name: GetAccountInvitationForUser :one
SELECT p.* FROM investment_account_participants p
JOIN investment_accounts a ON a.id = p.account_id
WHERE p.id = $1 AND (p.user_id = $2 OR lower(p.email::text) = lower($3::text)) AND p.status <> 'REMOVED';

-- name: GetMyAccountParticipation :one
-- An ACTIVE participation of the user that can be left.
SELECT p.* FROM investment_account_participants p
JOIN investment_accounts a ON a.id = p.account_id
WHERE p.id = $1 AND p.user_id = $2 AND p.status = 'ACTIVE';

-- name: GetAccountParticipationForViewer :one
-- The viewer's live participant row of a shared account, as seen from the space it is attached to.
SELECT * FROM investment_account_participants
WHERE account_id = $1 AND user_id = $2 AND attached_space_id = $3
  AND status = 'ACTIVE' AND role = 'PARTICIPANT';

-- name: ListSharedInAccounts :many
-- Accounts of other spaces that a participant attached to this space.
SELECT a.*, p.share_bps AS my_share_bps, p.id AS my_participant_id
FROM investment_account_participants p
JOIN investment_accounts a ON a.id = p.account_id AND a.space_id <> p.attached_space_id
WHERE p.attached_space_id = $1 AND p.status = 'ACTIVE' AND p.role = 'PARTICIPANT'
ORDER BY a.created_at, a.id;

-- name: ListSharedInInvestmentsViaAccount :many
-- Investments grouped under an account that a participant attached to this space (effective
-- share resolution: a holding inside a shared account inherits the account's shares).
SELECT i.*, ap.share_bps AS my_share_bps, ap.id AS my_participant_id
FROM investment_account_participants ap
JOIN investment_accounts a ON a.id = ap.account_id
JOIN investments i ON i.account_id = a.id AND i.deleted_at IS NULL
WHERE ap.attached_space_id = $1 AND ap.status = 'ACTIVE' AND ap.role = 'PARTICIPANT'
  AND (sqlc.narg('asset_type')::text IS NULL OR i.asset_type = sqlc.narg('asset_type')::text)
ORDER BY i.created_at, i.id;
