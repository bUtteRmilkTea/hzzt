// Package investmentaccounts implements P18: investment accounts (a securities
// account, an exchange or a funds account) that group investments, show a combined
// valuation, and can be shared as a whole — replacing the free-text wrapper field.
package investmentaccounts

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/db"
	"github.com/JonathanRainee/hzzt/internal/db/sqlc"
	"github.com/JonathanRainee/hzzt/internal/investments"
	"github.com/JonathanRainee/hzzt/internal/platform/apperror"
)

// Error codes owned by this package (see plan Appendix B).
const (
	CodeAccountNotFound = investments.CodeAccountNotFound
	CodeNameTaken       = "ACCOUNT_NAME_TAKEN"
	CodeNotEmpty        = "ACCOUNT_NOT_EMPTY"
)

var (
	errAccountNF = apperror.New(404, CodeAccountNotFound, "Investment account not found")
	errNameTaken = apperror.Conflict(CodeNameTaken, "An account with this name already exists")
)

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// DB is what the service needs; *pgxpool.Pool and pgx.Tx both satisfy it.
type DB interface {
	sqlc.DBTX
	db.TxStarter
}

// Service holds investment-account logic.
type Service struct {
	db          DB
	q           *sqlc.Queries
	investments *investments.Service
	now         func() time.Time
}

// NewService builds the service; now may be nil.
func NewService(database DB, inv *investments.Service, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db: database, q: sqlc.New(database), investments: inv, now: now}
}

// Account is an account with its combined valuation (the viewer's share: the whole
// account unless it is shared) and holdings count, in the space's base currency.
type Account struct {
	sqlc.InvestmentAccount
	Value        decimal.Decimal
	Cost         decimal.Decimal
	UnrealizedPL decimal.Decimal
	Holdings     int
	Currency     string
	// Ownership is OWNER for this space's own accounts and SHARED_IN for ones shared in.
	Ownership  string
	MyShareBps int
}

func validateKind(kind string) error {
	switch kind {
	case investments.KindSecurities, investments.KindExchange, investments.KindFunds:
		return nil
	default:
		return apperror.Validation("Validation failed", map[string]any{"kind": "must be one of: SECURITIES EXCHANGE FUNDS"})
	}
}

func validateName(name string) (string, error) {
	n := name
	if len(n) == 0 || len(n) > 60 {
		return "", apperror.Validation("Validation failed", map[string]any{"name": "must be 1 to 60 characters"})
	}
	return n, nil
}

// Create makes a new account, owned by userID.
func (s *Service) Create(ctx context.Context, spaceID, userID uuid.UUID, name, kind string) (sqlc.InvestmentAccount, error) {
	name, err := validateName(name)
	if err != nil {
		return sqlc.InvestmentAccount{}, err
	}
	if err := validateKind(kind); err != nil {
		return sqlc.InvestmentAccount{}, err
	}
	var acc sqlc.InvestmentAccount
	err = db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		acc, err = s.q.WithTx(tx).CreateAccount(ctx, sqlc.CreateAccountParams{SpaceID: spaceID, Name: name, Kind: kind, CreatedByID: userID})
		return err
	})
	if isUniqueViolation(err) {
		return sqlc.InvestmentAccount{}, errNameTaken
	}
	return acc, err
}

// valuationOf sums an account's holdings from the viewer's portfolio (already
// shared-in aware and valued at the viewer's share), and reports the viewer's own
// share of the account if it is shared.
func (s *Service) valuationOf(ctx context.Context, spaceID, viewerID uuid.UUID, acc sqlc.InvestmentAccount, ownership string, myShareBps int) (Account, error) {
	res, err := s.investments.List(ctx, spaceID, "", true, viewerID)
	if err != nil {
		return Account{}, err
	}
	out := Account{InvestmentAccount: acc, Currency: res.Summary.Currency, Ownership: ownership, MyShareBps: myShareBps}
	for _, it := range res.Items {
		if !it.Investment.AccountID.Valid || it.Investment.AccountID.UUID != acc.ID {
			continue
		}
		out.Holdings++
		if b := it.Valuation.Base; b != nil {
			out.Value = out.Value.Add(b.MarketValue)
			out.Cost = out.Cost.Add(b.CostBasis)
			out.UnrealizedPL = out.UnrealizedPL.Add(b.UnrealizedPL)
		}
	}
	return out, nil
}

// List returns the space's own accounts (owner) with their combined valuation.
func (s *Service) List(ctx context.Context, spaceID, viewerID uuid.UUID) ([]Account, error) {
	rows, err := s.q.ListAccounts(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	out := make([]Account, 0, len(rows))
	for _, r := range rows {
		a, err := s.valuationOf(ctx, spaceID, viewerID, r, OwnershipOwner, TotalBps)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// Get returns one owned account with its combined valuation.
func (s *Service) Get(ctx context.Context, spaceID, viewerID, id uuid.UUID) (Account, error) {
	acc, err := s.q.GetAccount(ctx, sqlc.GetAccountParams{ID: id, SpaceID: spaceID})
	if err == nil {
		return s.valuationOf(ctx, spaceID, viewerID, acc, OwnershipOwner, TotalBps)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Account{}, err
	}
	// Not owned by this space: perhaps it is shared into it.
	owned, err := s.q.GetAccountByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, errAccountNF
	}
	if err != nil {
		return Account{}, err
	}
	part, err := s.q.GetAccountParticipationForViewer(ctx, sqlc.GetAccountParticipationForViewerParams{
		AccountID: id, UserID: uuid.NullUUID{UUID: viewerID, Valid: true}, AttachedSpaceID: uuid.NullUUID{UUID: spaceID, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, errAccountNF
	}
	if err != nil {
		return Account{}, err
	}
	return s.valuationOf(ctx, spaceID, viewerID, owned, OwnershipSharedIn, int(part.ShareBps))
}

// Rename changes an account's name (owner space only).
func (s *Service) Rename(ctx context.Context, spaceID, viewerID, id uuid.UUID, name string) (sqlc.InvestmentAccount, error) {
	name, err := validateName(name)
	if err != nil {
		return sqlc.InvestmentAccount{}, err
	}
	var acc sqlc.InvestmentAccount
	err = db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		acc, err = s.q.WithTx(tx).RenameAccount(ctx, sqlc.RenameAccountParams{ID: id, SpaceID: spaceID, Name: name})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.InvestmentAccount{}, errAccountNF
	}
	if isUniqueViolation(err) {
		return sqlc.InvestmentAccount{}, errNameTaken
	}
	return acc, err
}

// Archive hides an account from the active list without requiring it to be empty.
func (s *Service) Archive(ctx context.Context, spaceID, viewerID, id uuid.UUID) (sqlc.InvestmentAccount, error) {
	acc, err := s.q.ArchiveAccount(ctx, sqlc.ArchiveAccountParams{ID: id, SpaceID: spaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.InvestmentAccount{}, errAccountNF
	}
	return acc, err
}

// Unarchive brings an archived account back to the active list.
func (s *Service) Unarchive(ctx context.Context, spaceID, viewerID, id uuid.UUID) (sqlc.InvestmentAccount, error) {
	acc, err := s.q.UnarchiveAccount(ctx, sqlc.UnarchiveAccountParams{ID: id, SpaceID: spaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.InvestmentAccount{}, errAccountNF
	}
	return acc, err
}

// Delete removes an account; it must hold no investments (409 ACCOUNT_NOT_EMPTY — archive it instead).
func (s *Service) Delete(ctx context.Context, spaceID, viewerID, id uuid.UUID) error {
	if _, err := s.q.GetAccount(ctx, sqlc.GetAccountParams{ID: id, SpaceID: spaceID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errAccountNF
		}
		return err
	}
	n, err := s.q.CountInvestmentsInAccount(ctx, uuid.NullUUID{UUID: id, Valid: true})
	if err != nil {
		return err
	}
	if n > 0 {
		return apperror.Conflict(CodeNotEmpty, "This account still holds investments; archive it instead, or move them out first").
			WithDetails(map[string]any{"holdings": n})
	}
	rows, err := s.q.DeleteAccount(ctx, sqlc.DeleteAccountParams{ID: id, SpaceID: spaceID})
	if err != nil {
		return err
	}
	if rows == 0 {
		return errAccountNF
	}
	return nil
}
