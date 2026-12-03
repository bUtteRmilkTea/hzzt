package investmentaccounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/db"
	"github.com/JonathanRainee/hzzt/internal/db/sqlc"
	"github.com/JonathanRainee/hzzt/internal/platform/apperror"
)

// Participant roles and statuses (shared with internal/investments and internal/wallets; same shape).
const (
	RoleOwner       = "OWNER"
	RoleParticipant = "PARTICIPANT"

	StatusActive   = "ACTIVE"
	StatusInvited  = "INVITED"
	StatusDeclined = "DECLINED"
	StatusRemoved  = "REMOVED"

	// MaxParticipants is the most people (owner included) one account can be shared with.
	MaxParticipants = 10
	// TotalBps is 100.00%.
	TotalBps = 10000

	// Ownership of an account as seen from a space.
	OwnershipOwner    = "OWNER"
	OwnershipSharedIn = "SHARED_IN"
)

// Error codes owned by sharing (see plan Appendix B; same codes as internal/investments and internal/wallets).
const (
	CodeShareTotalInvalid     = "SHARE_TOTAL_INVALID"
	CodeParticipantLimit      = "PARTICIPANT_LIMIT"
	CodeOwnerOnly             = "OWNER_ONLY"
	CodeShareInvitationNF     = "SHARE_INVITATION_NOT_FOUND"
	CodeShareInvitationClosed = "SHARE_INVITATION_ANSWERED"
	CodeShareOwnerCannotLeave = "SHARE_OWNER_CANNOT_LEAVE"
)

var (
	errInvitationNF     = apperror.New(404, CodeShareInvitationNF, "Invitation not found")
	errInvitationDone   = apperror.Conflict(CodeShareInvitationClosed, "This invitation has already been answered")
	errOwnerCannotLeave = apperror.Unprocessable(CodeShareOwnerCannotLeave, "The owner cannot leave a shared account; stop sharing instead")
)

// ownerOnlyError is a 403 carrying the OWNER_ONLY code.
func ownerOnlyError() error {
	return &apperror.AppError{Code: CodeOwnerOnly, HTTPStatus: 403, Message: "Only the owner of a shared account can do this"}
}

// ParticipantView is a participant as shown to a viewer.
type ParticipantView struct {
	ID          uuid.UUID
	Role        string
	DisplayName string
	Email       *string // full for the owner, masked for everyone else, nil for name-only
	ShareBps    int
	Status      string
	IsMe        bool
	InvitedAt   time.Time
}

// MaskEmail hides most of an address: jane@example.com → j***@example.com.
func MaskEmail(e string) string {
	at := strings.LastIndex(e, "@")
	if at < 1 {
		return "***"
	}
	return e[:1] + "***" + e[at:]
}

func viewOf(p sqlc.InvestmentAccountParticipant, viewer uuid.UUID, full bool) ParticipantView {
	v := ParticipantView{
		ID: p.ID, Role: p.Role, DisplayName: p.DisplayName, ShareBps: int(p.ShareBps), Status: p.Status,
		IsMe: p.UserID.Valid && p.UserID.UUID == viewer, InvitedAt: p.InvitedAt.UTC(),
	}
	if p.Email != nil {
		e := *p.Email
		if !full {
			e = MaskEmail(e)
		}
		v.Email = &e
	}
	return v
}

// --- participants (owner) ----------------------------------------------------------

// ParticipantInput is one entry of the full replacement list.
type ParticipantInput struct {
	ParticipantID *uuid.UUID
	Email         string // normalized (trimmed, lower-case) or ""
	DisplayName   string
	SharePct      decimal.Decimal
	IsOwner       bool
}

func validationField(field, msg string) error {
	return apperror.Validation("Validation failed", map[string]any{field: msg})
}

// shareBps converts a percentage with up to 2 decimals to basis points.
func shareBps(pct decimal.Decimal) (int, bool) {
	if !pct.Round(2).Equal(pct) || pct.LessThan(decimal.RequireFromString("0.01")) || pct.GreaterThan(decimal.NewFromInt(100)) {
		return 0, false
	}
	return int(pct.Mul(decimal.NewFromInt(100)).IntPart()), true
}

func snapshotOf(rows []sqlc.InvestmentAccountParticipant) []byte {
	type row struct {
		ID          uuid.UUID `json:"id"`
		Role        string    `json:"role"`
		DisplayName string    `json:"displayName"`
		Email       *string   `json:"email,omitempty"`
		ShareBps    int32     `json:"shareBps"`
		Status      string    `json:"status"`
	}
	out := make([]row, 0, len(rows))
	for _, r := range rows {
		out = append(out, row{r.ID, r.Role, r.DisplayName, r.Email, r.ShareBps, r.Status})
	}
	b, _ := json.Marshal(out)
	return b
}

// lockAccount locks an account row for update, scoped to the space the caller is in.
func lockAccount(ctx context.Context, q *sqlc.Queries, spaceID, userID, id uuid.UUID) (sqlc.InvestmentAccount, error) {
	a, err := q.GetAccountForUpdate(ctx, sqlc.GetAccountForUpdateParams{ID: id, SpaceID: spaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return a, missOrOwnerOnly(ctx, q, spaceID, userID, id)
	}
	return a, err
}

// missOrOwnerOnly explains why an owned lookup missed: OWNER_ONLY for a
// shared-in account the user can see, 404 for everything else (no existence leak).
func missOrOwnerOnly(ctx context.Context, q *sqlc.Queries, spaceID, userID, id uuid.UUID) error {
	_, err := q.GetAccountForViewer(ctx, sqlc.GetAccountForViewerParams{ID: id, SpaceID: spaceID, UserID: uuid.NullUUID{UUID: userID, Valid: true}})
	switch {
	case err == nil:
		return ownerOnlyError()
	case errors.Is(err, pgx.ErrNoRows):
		return errAccountNF
	default:
		return err
	}
}

// Participants lists the participants of an owned account (owner only), with full emails.
func (s *Service) Participants(ctx context.Context, spaceID, accountID uuid.UUID, user sqlc.User) ([]ParticipantView, error) {
	a, err := s.q.GetAccount(ctx, sqlc.GetAccountParams{ID: accountID, SpaceID: spaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missOrOwnerOnly(ctx, s.q, spaceID, user.ID, accountID)
	}
	if err != nil {
		return nil, err
	}
	if a.CreatedByID != user.ID {
		return nil, ownerOnlyError()
	}
	rows, err := s.q.ListLiveAccountParticipants(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return views(rows, user.ID, true), nil
}

func views(rows []sqlc.InvestmentAccountParticipant, viewer uuid.UUID, full bool) []ParticipantView {
	out := make([]ParticipantView, 0, len(rows))
	for _, r := range rows {
		out = append(out, viewOf(r, viewer, full))
	}
	return out
}

// SetParticipants replaces the participant list of an account (owner only).
//
// The shares of all non-removed participants must add up to exactly 100.00%
// (SHARE_TOTAL_INVALID), the owner is one of them with a share above 0, and there
// are at most 10 (PARTICIPANT_LIMIT). People with an email become INVITED, name-only
// participants ACTIVE. Entries missing from the list are removed. The change is
// audited. Everything happens in one database transaction.
func (s *Service) SetParticipants(ctx context.Context, spaceID, accountID uuid.UUID, user sqlc.User, in []ParticipantInput) ([]ParticipantView, error) {
	var out []sqlc.InvestmentAccountParticipant
	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		acc, err := lockAccount(ctx, q, spaceID, user.ID, accountID)
		if err != nil {
			return err
		}
		if acc.CreatedByID != user.ID {
			return ownerOnlyError()
		}
		existing, err := q.ListLiveAccountParticipants(ctx, accountID)
		if err != nil {
			return err
		}
		plan, err := planParticipants(user, existing, in)
		if err != nil {
			return err
		}

		byID := map[uuid.UUID]sqlc.InvestmentAccountParticipant{}
		for _, e := range existing {
			byID[e.ID] = e
		}
		kept := map[uuid.UUID]bool{}
		for _, p := range plan {
			switch {
			case p.existingID != uuid.Nil:
				kept[p.existingID] = true
				if err := q.UpdateAccountParticipantShare(ctx, sqlc.UpdateAccountParticipantShareParams{ID: p.existingID, DisplayName: p.name, ShareBps: int32(p.bps)}); err != nil {
					return err
				}
			default:
				params := sqlc.InsertAccountParticipantParams{
					AccountID: accountID, Role: p.role, DisplayName: p.name, ShareBps: int32(p.bps), Status: p.status, InvitedAt: s.now().UTC(),
				}
				if p.userID != uuid.Nil {
					params.UserID = uuid.NullUUID{UUID: p.userID, Valid: true}
				}
				if p.email != "" {
					e := p.email
					params.Email = &e
				}
				if _, err := q.InsertAccountParticipant(ctx, params); err != nil {
					return err
				}
			}
		}
		for id := range byID {
			if !kept[id] {
				if err := q.RemoveAccountParticipant(ctx, id); err != nil {
					return err
				}
			}
		}

		out, err = q.ListLiveAccountParticipants(ctx, accountID)
		if err != nil {
			return err
		}
		if err := q.SetAccountShared(ctx, sqlc.SetAccountSharedParams{ID: accountID, IsShared: len(out) > 1}); err != nil {
			return err
		}
		return q.InsertAccountShareChange(ctx, sqlc.InsertAccountShareChangeParams{
			AccountID: accountID, ChangedByID: user.ID, Before: snapshotOf(existing), After: snapshotOf(out),
		})
	})
	if err != nil {
		return nil, err
	}
	return views(out, user.ID, true), nil
}

type plannedParticipant struct {
	existingID uuid.UUID // set when updating an existing row
	role       string
	userID     uuid.UUID
	name       string
	email      string
	bps        int
	status     string
}

// planParticipants validates the replacement list against the stored participants
// and works out what each entry becomes.
func planParticipants(owner sqlc.User, existing []sqlc.InvestmentAccountParticipant, in []ParticipantInput) ([]plannedParticipant, error) {
	if len(in) == 0 {
		return nil, validationField("participants", "must contain at least the owner")
	}
	if len(in) > MaxParticipants {
		return nil, apperror.Unprocessable(CodeParticipantLimit, fmt.Sprintf("An account can be shared with at most %d people, including you", MaxParticipants)).
			WithDetails(map[string]any{"max": MaxParticipants})
	}
	byID := map[uuid.UUID]sqlc.InvestmentAccountParticipant{}
	var ownerRow *sqlc.InvestmentAccountParticipant
	for i, e := range existing {
		byID[e.ID] = e
		if e.Role == RoleOwner {
			ownerRow = &existing[i]
		}
	}
	ownerEmail := strings.ToLower(owner.Email)

	var plan []plannedParticipant
	seenIDs, seenEmails := map[uuid.UUID]bool{}, map[string]bool{}
	total, owners := 0, 0
	for i, p := range in {
		field := fmt.Sprintf("participants[%d]", i)
		name := strings.TrimSpace(p.DisplayName)
		if name == "" || utf8.RuneCountInString(name) > 60 {
			return nil, validationField(field+".displayName", "must be 1 to 60 characters")
		}
		bps, ok := shareBps(p.SharePct)
		if !ok {
			return nil, validationField(field+".sharePct", "must be between 0.01 and 100 with at most 2 decimals")
		}
		if p.Email != "" {
			if _, err := mail.ParseAddress(p.Email); err != nil || len(p.Email) > 254 {
				return nil, validationField(field+".email", "must be a valid email address")
			}
			if seenEmails[p.Email] {
				return nil, validationField(field+".email", "appears more than once")
			}
			seenEmails[p.Email] = true
		}

		isOwner := p.IsOwner || (p.Email != "" && p.Email == ownerEmail) ||
			(p.ParticipantID != nil && ownerRow != nil && *p.ParticipantID == ownerRow.ID)
		var cur *sqlc.InvestmentAccountParticipant
		if p.ParticipantID != nil {
			e, ok := byID[*p.ParticipantID]
			if !ok || seenIDs[*p.ParticipantID] {
				return nil, validationField(field+".participantId", "is not a participant of this account")
			}
			cur = &e
			seenIDs[e.ID] = true
			if isOwner != (e.Role == RoleOwner) {
				return nil, validationField(field+".participantId", "does not match the owner flag")
			}
			if p.Email != "" && (e.Email == nil || !strings.EqualFold(*e.Email, p.Email)) && e.Role != RoleOwner {
				return nil, validationField(field+".email", "cannot be changed; remove the participant and add a new one")
			}
		}

		pp := plannedParticipant{name: name, bps: bps, email: p.Email}
		switch {
		case isOwner:
			owners++
			pp.role, pp.status, pp.userID, pp.email = RoleOwner, StatusActive, owner.ID, owner.Email
			if ownerRow != nil {
				pp.existingID = ownerRow.ID
				seenIDs[ownerRow.ID] = true
			}
		case cur != nil:
			pp.existingID, pp.role, pp.status = cur.ID, RoleParticipant, cur.Status
		default:
			pp.role = RoleParticipant
			if p.Email != "" {
				pp.status = StatusInvited
			} else {
				pp.status = StatusActive
			}
		}
		total += bps
		plan = append(plan, pp)
	}
	if owners != 1 {
		return nil, validationField("participants", "must include the owner exactly once (isOwner: true, or your own email)")
	}
	if total != TotalBps {
		return nil, apperror.Unprocessable(CodeShareTotalInvalid, fmt.Sprintf("Shares must add up to exactly 100.00%% (got %s%%)", bpsPct(total))).
			WithDetails(map[string]any{"total": bpsPct(total)})
	}
	return plan, nil
}

func bpsPct(bps int) string {
	return decimal.NewFromInt(int64(bps)).Div(decimal.NewFromInt(100)).StringFixed(2)
}

// StopSharing returns 100% to the owner and marks every other participant REMOVED (owner only).
func (s *Service) StopSharing(ctx context.Context, spaceID, accountID uuid.UUID, user sqlc.User) error {
	return db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		acc, err := lockAccount(ctx, q, spaceID, user.ID, accountID)
		if err != nil {
			return err
		}
		if acc.CreatedByID != user.ID {
			return ownerOnlyError()
		}
		existing, err := q.ListLiveAccountParticipants(ctx, accountID)
		if err != nil {
			return err
		}
		for _, p := range existing {
			if p.Role == RoleOwner {
				if err := q.UpdateAccountParticipantShare(ctx, sqlc.UpdateAccountParticipantShareParams{ID: p.ID, DisplayName: p.DisplayName, ShareBps: TotalBps}); err != nil {
					return err
				}
				continue
			}
			if err := q.RemoveAccountParticipant(ctx, p.ID); err != nil {
				return err
			}
		}
		after, err := q.ListLiveAccountParticipants(ctx, accountID)
		if err != nil {
			return err
		}
		if err := q.SetAccountShared(ctx, sqlc.SetAccountSharedParams{ID: accountID, IsShared: false}); err != nil {
			return err
		}
		if len(existing) == 0 {
			return nil
		}
		return q.InsertAccountShareChange(ctx, sqlc.InsertAccountShareChangeParams{
			AccountID: accountID, ChangedByID: user.ID, Before: snapshotOf(existing), After: snapshotOf(after),
		})
	})
}

// --- invitations (invitee) -----------------------------------------------------------

// Invitation is a pending invitation to co-own an account.
type Invitation struct {
	ParticipantID uuid.UUID
	ShareBps      int
	InvitedAt     time.Time
	OwnerName     string
	Name          string
	Kind          string
}

// Invitations lists pending invitations addressed to the user's id or account email.
func (s *Service) Invitations(ctx context.Context, user sqlc.User) ([]Invitation, error) {
	rows, err := s.q.ListInvitationsForUserAccounts(ctx, sqlc.ListInvitationsForUserAccountsParams{UserID: uuid.NullUUID{UUID: user.ID, Valid: true}, Column2: user.Email})
	if err != nil {
		return nil, err
	}
	out := make([]Invitation, 0, len(rows))
	for _, r := range rows {
		out = append(out, Invitation{
			ParticipantID: r.ID, ShareBps: int(r.ShareBps), InvitedAt: r.InvitedAt.UTC(), OwnerName: r.OwnerName,
			Name: r.AccountName, Kind: r.AccountKind,
		})
	}
	return out, nil
}

func (s *Service) invitationFor(ctx context.Context, q *sqlc.Queries, user sqlc.User, id uuid.UUID) (sqlc.InvestmentAccountParticipant, error) {
	p, err := q.GetAccountInvitationForUser(ctx, sqlc.GetAccountInvitationForUserParams{ID: id, UserID: uuid.NullUUID{UUID: user.ID, Valid: true}, Column3: user.Email})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errInvitationNF
	}
	return p, err
}

// AcceptInvitation attaches the shared account to one of the invitee's spaces.
// The invitee must be a member of that space.
func (s *Service) AcceptInvitation(ctx context.Context, user sqlc.User, participantID, spaceID uuid.UUID) (uuid.UUID, error) {
	var accountID uuid.UUID
	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		p, err := s.invitationFor(ctx, q, user, participantID)
		if err != nil {
			return err
		}
		if p.Status != StatusInvited {
			return errInvitationDone
		}
		if _, err := q.GetSpaceMembership(ctx, sqlc.GetSpaceMembershipParams{ID: spaceID, UserID: user.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperror.NotFound("Space not found")
			}
			return err
		}
		acc, err := q.GetAccountByID(ctx, p.AccountID)
		if err != nil {
			return err
		}
		if acc.SpaceID == spaceID {
			return validationField("spaceId", "must be one of your own spaces, not the space the account lives in")
		}
		if _, err := q.AcceptAccountInvitation(ctx, sqlc.AcceptAccountInvitationParams{ID: participantID, UserID: uuid.NullUUID{UUID: user.ID, Valid: true}, AttachedSpaceID: uuid.NullUUID{UUID: spaceID, Valid: true}}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errInvitationDone
			}
			return err
		}
		accountID = acc.ID
		return s.auditParticipant(ctx, q, user, p)
	})
	return accountID, err
}

// DeclineInvitation declines an invitation. The share stays allocated until the owner changes it.
func (s *Service) DeclineInvitation(ctx context.Context, user sqlc.User, participantID uuid.UUID) error {
	return db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		p, err := s.invitationFor(ctx, q, user, participantID)
		if err != nil {
			return err
		}
		if p.Status != StatusInvited {
			return errInvitationDone
		}
		if _, err := q.DeclineAccountInvitation(ctx, participantID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errInvitationDone
			}
			return err
		}
		return s.auditParticipant(ctx, q, user, p)
	})
}

// LeaveSharedAccount turns the user's participation into a name-only one: the
// share stays allocated, the user no longer sees the account and the owner
// finds the change in the audit trail.
func (s *Service) LeaveSharedAccount(ctx context.Context, user sqlc.User, participantID uuid.UUID) error {
	return db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		p, err := q.GetMyAccountParticipation(ctx, sqlc.GetMyAccountParticipationParams{ID: participantID, UserID: uuid.NullUUID{UUID: user.ID, Valid: true}})
		if errors.Is(err, pgx.ErrNoRows) {
			return errInvitationNF
		}
		if err != nil {
			return err
		}
		if p.Role == RoleOwner {
			return errOwnerCannotLeave
		}
		if _, err := q.LeaveSharedAccount(ctx, participantID); err != nil {
			return err
		}
		return s.auditParticipant(ctx, q, user, p)
	})
}

// auditParticipant records a participant-side change (accept, decline, leave) in the audit trail.
func (s *Service) auditParticipant(ctx context.Context, q *sqlc.Queries, user sqlc.User, before sqlc.InvestmentAccountParticipant) error {
	rows, err := q.ListLiveAccountParticipants(ctx, before.AccountID)
	if err != nil {
		return err
	}
	prev := make([]sqlc.InvestmentAccountParticipant, 0, len(rows))
	for _, r := range rows {
		if r.ID == before.ID {
			r = before
		}
		prev = append(prev, r)
	}
	return q.InsertAccountShareChange(ctx, sqlc.InsertAccountShareChangeParams{
		AccountID: before.AccountID, ChangedByID: user.ID, Before: snapshotOf(prev), After: snapshotOf(rows),
	})
}

// ShareChanges returns the audit trail of an owned account (newest first).
func (s *Service) ShareChanges(ctx context.Context, spaceID, accountID, userID uuid.UUID) ([]sqlc.InvestmentAccountShareChange, error) {
	acc, err := s.q.GetAccount(ctx, sqlc.GetAccountParams{ID: accountID, SpaceID: spaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missOrOwnerOnly(ctx, s.q, spaceID, userID, accountID)
	}
	if err != nil {
		return nil, err
	}
	if acc.CreatedByID != userID {
		return nil, ownerOnlyError()
	}
	return s.q.ListAccountShareChanges(ctx, accountID)
}

// ListSharedIn returns the accounts of other spaces that have been shared into spaceID,
// with the viewer's own share of each (as a listing entry; valuation is fetched separately
// via Get, since a shared-in account's holdings come from the owner's investments list).
func (s *Service) ListSharedIn(ctx context.Context, spaceID uuid.UUID) ([]sqlc.ListSharedInAccountsRow, error) {
	return s.q.ListSharedInAccounts(ctx, uuid.NullUUID{UUID: spaceID, Valid: true})
}
