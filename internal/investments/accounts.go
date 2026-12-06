package investments

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JonathanRainee/hzzt/internal/db/sqlc"
	"github.com/JonathanRainee/hzzt/internal/platform/apperror"
)

// Error codes owned by account assignment (see plan Appendix B).
const (
	CodeAccountNotFound           = "ACCOUNT_NOT_FOUND"
	CodeAccountKindMismatch       = "ACCOUNT_KIND_MISMATCH"
	CodeInvestmentHasParticipants = "INVESTMENT_HAS_PARTICIPANTS"
)

var errAccountNF = apperror.New(404, CodeAccountNotFound, "Investment account not found")

// resolveAccountAssignment validates that accountID can be set on an investment of
// assetType in spaceID: the account must exist there (not archived), its kind must
// match the asset type, and — only when the investment is itself individually shared
// (currentlyShared) — the target account must not be shared (409
// INVESTMENT_HAS_PARTICIPANTS): remove the investment's own participants first.
// A nil accountID always resolves to "ungrouped", never an error.
func (s *Service) resolveAccountAssignment(ctx context.Context, q *sqlc.Queries, spaceID uuid.UUID, accountID *uuid.UUID, assetType string, currentlyShared bool) (uuid.NullUUID, error) {
	if accountID == nil {
		return uuid.NullUUID{}, nil
	}
	acc, err := q.GetAccount(ctx, sqlc.GetAccountParams{ID: *accountID, SpaceID: spaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.NullUUID{}, errAccountNF
	}
	if err != nil {
		return uuid.NullUUID{}, err
	}
	kind, _ := KindForAssetType(assetType)
	if acc.Kind != kind {
		return uuid.NullUUID{}, apperror.Unprocessable(CodeAccountKindMismatch,
			"A "+acc.Kind+" account cannot hold a "+assetType+" investment").
			WithDetails(map[string]any{"accountKind": acc.Kind, "assetType": assetType})
	}
	if currentlyShared && acc.IsShared {
		return uuid.NullUUID{}, apperror.Conflict(CodeInvestmentHasParticipants,
			"This investment is shared with its own participants; stop sharing it before moving it into a shared account")
	}
	return uuid.NullUUID{UUID: acc.ID, Valid: true}, nil
}

// AccountNames maps every account of the space (including archived ones, so a
// grouping built from older items still finds a label) to its display name, for
// Group's accountNames parameter.
func (s *Service) AccountNames(ctx context.Context, spaceID uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := s.q.ListAccounts(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}

// accountParticipantsAsInvestment adapts an account's participants to the shape the
// sharing/valuation code already understands, so shareOf, views, AllocateRealized etc.
// work unchanged whether a share comes from the investment itself or from its account.
func accountParticipantsAsInvestment(rows []sqlc.InvestmentAccountParticipant, investmentID uuid.UUID) []sqlc.InvestmentParticipant {
	out := make([]sqlc.InvestmentParticipant, len(rows))
	for i, r := range rows {
		out[i] = sqlc.InvestmentParticipant{
			ID: r.ID, InvestmentID: investmentID, Role: r.Role, UserID: r.UserID, DisplayName: r.DisplayName,
			Email: r.Email, ShareBps: r.ShareBps, Status: r.Status, AttachedSpaceID: r.AttachedSpaceID,
			InvitedAt: r.InvitedAt, RespondedAt: r.RespondedAt,
		}
	}
	return out
}
