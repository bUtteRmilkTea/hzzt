// Package recurring implements planned recurring income (salary) and expenses (rent,
// subscriptions). A plan never posts money by itself: when its next due date arrives it is
// "due", and the user confirms it (which records a real INCOME or EXPENSE transaction on the
// chosen wallet) or skips that occurrence.
package recurring

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/db"
	"github.com/JonathanRainee/hzzt/internal/db/sqlc"
	"github.com/JonathanRainee/hzzt/internal/platform/apperror"
	"github.com/JonathanRainee/hzzt/internal/transactions"
)

// Error codes owned by this package.
const (
	CodePlanNotFound = "RECURRING_PLAN_NOT_FOUND"
	CodeNotDue       = "RECURRING_NOT_DUE"
	CodePaused       = "RECURRING_PLAN_PAUSED"
	CodeEnded        = "RECURRING_PLAN_ENDED"

	codeWalletNotFound       = "WALLET_NOT_FOUND"
	codeCategoryNotFound     = "CATEGORY_NOT_FOUND"
	codeCategoryTypeMismatch = "CATEGORY_TYPE_MISMATCH"
)

var (
	errPlanNF     = apperror.New(404, CodePlanNotFound, "Recurring plan not found")
	errWalletNF   = apperror.New(404, codeWalletNotFound, "Wallet not found")
	errCategoryNF = apperror.New(404, codeCategoryNotFound, "Category not found")
	errTypeMis    = apperror.Unprocessable(codeCategoryTypeMismatch, "The category type does not match the plan type")
	errPaused     = apperror.Unprocessable(CodePaused, "This plan is paused; resume it first")
	errEnded      = apperror.Unprocessable(CodeEnded, "This plan has ended")
	errNotDue     = apperror.Unprocessable(CodeNotDue, "This plan is not due yet")
)

// DB is what the service needs; *pgxpool.Pool and pgx.Tx both satisfy it.
type DB interface {
	sqlc.DBTX
	db.TxStarter
}

// Service holds recurring plan logic.
type Service struct {
	db  DB
	q   *sqlc.Queries
	txs *transactions.Service
	now func() time.Time
}

// NewService builds the service; now may be nil.
func NewService(database DB, txs *transactions.Service, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db: database, q: sqlc.New(database), txs: txs, now: now}
}

// Plan is a plan with the names of the wallet and category it points at.
type Plan = sqlc.ListRecurringPlansRow

// Today is the calendar date now in loc (as a UTC-midnight carrier).
func (s *Service) Today(loc *time.Location) time.Time {
	n := s.now().In(loc)
	return date(n.Year(), n.Month(), n.Day())
}

// IsDue reports whether the plan waits for a confirmation on `today`.
func IsDue(p Plan, today time.Time) bool {
	return p.IsActive && p.NextDueDate != nil && !p.NextDueDate.After(today)
}

// Input is the full editable state of a plan.
type Input struct {
	Kind       string
	Name       string
	Amount     decimal.Decimal
	WalletID   uuid.UUID
	CategoryID *uuid.UUID
	Note       *string
	Frequency  string
	DayOfMonth *int // MONTHLY only
	StartDate  time.Time
	EndDate    *time.Time
	IsActive   bool
}

func (in Input) schedule() Schedule {
	dom := 0
	if in.DayOfMonth != nil {
		dom = *in.DayOfMonth
	}
	return Schedule{Frequency: in.Frequency, Start: in.StartDate, DayOfMonth: dom, End: in.EndDate}
}

// firstDue is a plan's first occurrence from today on, after the last one already handled; a
// plan never starts with a backlog and never offers an occurrence twice.
func (in Input) firstDue(today time.Time, lastHandled *time.Time) *time.Time {
	from := today
	if lastHandled != nil && !lastHandled.Before(from) {
		from = lastHandled.AddDate(0, 0, 1)
	}
	return in.schedule().First(from)
}

func (s *Service) check(ctx context.Context, q *sqlc.Queries, spaceID uuid.UUID, in Input) error {
	if _, err := q.GetWallet(ctx, sqlc.GetWalletParams{ID: in.WalletID, SpaceID: spaceID}); errors.Is(err, pgx.ErrNoRows) {
		return errWalletNF
	} else if err != nil {
		return err
	}
	if in.CategoryID != nil {
		c, err := q.GetCategory(ctx, sqlc.GetCategoryParams{ID: *in.CategoryID, SpaceID: spaceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errCategoryNF
		}
		if err != nil {
			return err
		}
		if c.Type != in.Kind {
			return errTypeMis
		}
	}
	return nil
}

func i16(p *int) *int16 {
	if p == nil {
		return nil
	}
	v := int16(*p)
	return &v
}

func nu(id *uuid.UUID) uuid.NullUUID {
	if id == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *id, Valid: true}
}

// List returns the space's plans: due ones first by date, ended ones last.
func (s *Service) List(ctx context.Context, spaceID uuid.UUID) ([]Plan, error) {
	return s.q.ListRecurringPlans(ctx, sqlc.ListRecurringPlansParams{SpaceID: spaceID})
}

// Get returns one plan.
func (s *Service) Get(ctx context.Context, spaceID, id uuid.UUID) (Plan, error) {
	rows, err := s.q.ListRecurringPlans(ctx, sqlc.ListRecurringPlansParams{SpaceID: spaceID, ID: uuid.NullUUID{UUID: id, Valid: true}})
	if err != nil {
		return Plan{}, err
	}
	if len(rows) == 0 {
		return Plan{}, errPlanNF
	}
	return rows[0], nil
}

// Create validates and stores a plan; today is the user's today.
func (s *Service) Create(ctx context.Context, spaceID, userID uuid.UUID, in Input, today time.Time) (Plan, error) {
	var id uuid.UUID
	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := s.check(ctx, q, spaceID, in); err != nil {
			return err
		}
		var err error
		id, err = q.CreateRecurringPlan(ctx, sqlc.CreateRecurringPlanParams{
			SpaceID: spaceID, Kind: in.Kind, Name: in.Name, Amount: in.Amount, WalletID: in.WalletID,
			CategoryID: nu(in.CategoryID), Note: in.Note, Frequency: in.Frequency, DayOfMonth: i16(in.DayOfMonth),
			StartDate: in.StartDate, EndDate: in.EndDate, NextDueDate: in.firstDue(today, nil), IsActive: in.IsActive, CreatedByID: userID,
		})
		return err
	})
	if err != nil {
		return Plan{}, err
	}
	return s.Get(ctx, spaceID, id)
}

// Current is the stored state of a plan as an Input, for the handler to patch.
func Current(p sqlc.RecurringPlan) Input {
	in := Input{
		Kind: p.Kind, Name: p.Name, Amount: p.Amount, WalletID: p.WalletID, Note: p.Note, Frequency: p.Frequency,
		StartDate: p.StartDate, EndDate: p.EndDate, IsActive: p.IsActive,
	}
	if p.CategoryID.Valid {
		id := p.CategoryID.UUID
		in.CategoryID = &id
	}
	if p.DayOfMonth != nil {
		v := int(*p.DayOfMonth)
		in.DayOfMonth = &v
	}
	return in
}

func sameDate(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func (in Input) scheduleDiffers(o Input) bool {
	dom := func(i Input) int {
		if i.DayOfMonth == nil {
			return 0
		}
		return *i.DayOfMonth
	}
	return in.Frequency != o.Frequency || dom(in) != dom(o) || !in.StartDate.Equal(o.StartDate) || !sameDate(in.EndDate, o.EndDate)
}

// Update applies a change: the handler reads the current state with Current, patches it and
// passes the result here. The next due date is recomputed when the schedule changed or a paused
// plan resumes (missed occurrences while paused are not owed); otherwise it is kept.
func (s *Service) Update(ctx context.Context, spaceID, id uuid.UUID, patch func(cur Input) (Input, error), today time.Time) (Plan, error) {
	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		cur, err := q.GetRecurringPlanForUpdate(ctx, sqlc.GetRecurringPlanForUpdateParams{ID: id, SpaceID: spaceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errPlanNF
		}
		if err != nil {
			return err
		}
		old := Current(cur)
		in, err := patch(old)
		if err != nil {
			return err
		}
		if err := s.check(ctx, q, spaceID, in); err != nil {
			return err
		}
		next := cur.NextDueDate
		if in.scheduleDiffers(old) || (in.IsActive && !old.IsActive) {
			next = in.firstDue(today, cur.LastHandledDate)
		}
		return q.UpdateRecurringPlan(ctx, sqlc.UpdateRecurringPlanParams{
			ID: id, SpaceID: spaceID, Kind: in.Kind, Name: in.Name, Amount: in.Amount, WalletID: in.WalletID,
			CategoryID: nu(in.CategoryID), Note: in.Note, Frequency: in.Frequency, DayOfMonth: i16(in.DayOfMonth),
			StartDate: in.StartDate, EndDate: in.EndDate, NextDueDate: next, IsActive: in.IsActive,
		})
	})
	if err != nil {
		return Plan{}, err
	}
	return s.Get(ctx, spaceID, id)
}

// Delete removes a plan; transactions it already posted stay.
func (s *Service) Delete(ctx context.Context, spaceID, id uuid.UUID) error {
	n, err := s.q.SoftDeleteRecurringPlan(ctx, sqlc.SoftDeleteRecurringPlanParams{ID: id, SpaceID: spaceID})
	if err != nil {
		return err
	}
	if n == 0 {
		return errPlanNF
	}
	return nil
}

// lock loads a plan for a state change and checks it can act.
func lock(ctx context.Context, q *sqlc.Queries, spaceID, id uuid.UUID) (sqlc.RecurringPlan, time.Time, error) {
	p, err := q.GetRecurringPlanForUpdate(ctx, sqlc.GetRecurringPlanForUpdateParams{ID: id, SpaceID: spaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, time.Time{}, errPlanNF
	}
	if err != nil {
		return p, time.Time{}, err
	}
	switch {
	case !p.IsActive:
		return p, time.Time{}, errPaused
	case p.NextDueDate == nil:
		return p, time.Time{}, errEnded
	}
	return p, *p.NextDueDate, nil
}

func (s *Service) advance(ctx context.Context, q *sqlc.Queries, p sqlc.RecurringPlan, due time.Time) error {
	return q.AdvanceRecurringPlan(ctx, sqlc.AdvanceRecurringPlanParams{ID: p.ID, SpaceID: p.SpaceID, NextDueDate: Current(p).schedule().Next(due), LastHandledDate: &due})
}

// Confirm records the due occurrence as a real transaction and moves the plan to its next date,
// atomically under a row lock (a double click on a single due occurrence finds the plan already advanced and is refused as not due).
// amount overrides the plan's amount for this occurrence only (a salary that varies).
func (s *Service) Confirm(ctx context.Context, spaceID, userID, id uuid.UUID, amount *decimal.Decimal, loc *time.Location) (Plan, uuid.UUID, error) {
	today := s.Today(loc)
	var txID uuid.UUID
	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		p, due, err := lock(ctx, q, spaceID, id)
		if err != nil {
			return err
		}
		if due.After(today) {
			return errNotDue
		}
		amt := p.Amount
		if amount != nil {
			amt = *amount
		}
		// Past occurrences are recorded on their own day (noon, local); today's, right now.
		at := time.Date(due.Year(), due.Month(), due.Day(), 12, 0, 0, 0, loc).UTC()
		if at.After(s.now()) {
			at = s.now().UTC()
		}
		name := p.Name
		txID, err = s.txs.CreateInTx(ctx, tx, spaceID, userID, transactions.CreateInput{
			Type: p.Kind, WalletID: p.WalletID, Amount: amt, CategoryID: catPtr(p.CategoryID), Title: &name, Note: p.Note, OccurredAt: &at,
		})
		if err != nil {
			return err
		}
		return s.advance(ctx, q, p, due)
	})
	if err != nil {
		return Plan{}, uuid.Nil, err
	}
	plan, err := s.Get(ctx, spaceID, id)
	return plan, txID, err
}

// Skip moves an active plan past its next occurrence without recording anything.
func (s *Service) Skip(ctx context.Context, spaceID, id uuid.UUID) (Plan, error) {
	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		p, due, err := lock(ctx, q, spaceID, id)
		if err != nil {
			return err
		}
		return s.advance(ctx, q, p, due)
	})
	if err != nil {
		return Plan{}, err
	}
	return s.Get(ctx, spaceID, id)
}

func catPtr(n uuid.NullUUID) *uuid.UUID {
	if !n.Valid {
		return nil
	}
	return &n.UUID
}
