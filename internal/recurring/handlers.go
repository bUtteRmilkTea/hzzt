package recurring

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/auth"
	"github.com/JonathanRainee/hzzt/internal/platform/apperror"
	"github.com/JonathanRainee/hzzt/internal/platform/httpx"
	"github.com/JonathanRainee/hzzt/internal/spaces"
)

// Handler exposes the recurring plan endpoints.
type Handler struct {
	svc    *Service
	auth   *auth.Service
	spaces *spaces.Service
}

// NewHandler creates the HTTP layer.
func NewHandler(svc *Service, authSvc *auth.Service, spacesSvc *spaces.Service) *Handler {
	return &Handler{svc: svc, auth: authSvc, spaces: spacesSvc}
}

// Mount registers the routes on r (the /api/v1 router). Any space member may manage plans.
func (h *Handler) Mount(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(h.auth.Middleware, h.spaces.Middleware)
		const p = "/spaces/{spaceId}/recurring-plans"
		r.Get(p, h.list)
		r.Post(p, h.create)
		r.Get(p+"/{id}", h.get)
		r.Patch(p+"/{id}", h.update)
		r.Delete(p+"/{id}", h.delete)
		r.Post(p+"/{id}/confirm", h.confirm)
		r.Post(p+"/{id}/skip", h.skip)
	})
}

// --- DTOs ------------------------------------------------------------------

// PlanDTO is the public representation of a recurring plan.
type PlanDTO struct {
	ID             uuid.UUID       `json:"id"`
	Kind           string          `json:"kind" enums:"INCOME,EXPENSE"`
	Name           string          `json:"name"`
	Amount         decimal.Decimal `json:"amount" swaggertype:"string" example:"5000000"` // in the wallet's currency
	WalletID       uuid.UUID       `json:"walletId"`
	WalletName     string          `json:"walletName"`
	WalletIcon     string          `json:"walletIcon"`
	WalletCurrency string          `json:"walletCurrency" example:"IDR"`
	// WalletDeleted: the wallet was deleted; edit the plan to pick another before confirming.
	WalletDeleted bool       `json:"walletDeleted"`
	CategoryID    *uuid.UUID `json:"categoryId"`
	CategoryName  *string    `json:"categoryName"`
	CategoryIcon  *string    `json:"categoryIcon"`
	Note          *string    `json:"note"`
	Frequency     string     `json:"frequency" enums:"WEEKLY,MONTHLY,YEARLY"`
	DayOfMonth    *int       `json:"dayOfMonth"` // MONTHLY only
	StartDate     string     `json:"startDate" example:"2026-12-25"`
	EndDate       *string    `json:"endDate" example:"2027-12-25"`
	// NextDueDate is the next occurrence waiting to be confirmed or skipped; null once the plan has ended.
	NextDueDate *string `json:"nextDueDate" example:"2026-12-25"`
	// Status is ACTIVE, PAUSED or ENDED.
	Status    string    `json:"status" enums:"ACTIVE,PAUSED,ENDED"`
	IsActive  bool      `json:"isActive"`
	IsDue     bool      `json:"isDue"` // active and NextDueDate is today or earlier (the user's today)
	CreatedAt time.Time `json:"createdAt"`
}

const dayFmt = "2006-01-02"

func dayPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format(dayFmt)
	return &s
}

func toDTO(p Plan, today time.Time) PlanDTO {
	d := PlanDTO{
		ID: p.ID, Kind: p.Kind, Name: p.Name, Amount: p.Amount, WalletID: p.WalletID, WalletName: p.WalletName,
		WalletIcon: p.WalletIcon, WalletCurrency: strings.TrimSpace(p.WalletCurrency), WalletDeleted: p.WalletDeleted,
		CategoryName: p.CategoryName, CategoryIcon: p.CategoryIcon, Note: p.Note, Frequency: p.Frequency,
		StartDate: p.StartDate.Format(dayFmt), EndDate: dayPtr(p.EndDate), NextDueDate: dayPtr(p.NextDueDate),
		IsActive: p.IsActive, IsDue: IsDue(p, today), CreatedAt: p.CreatedAt.UTC(),
	}
	if p.CategoryID.Valid {
		id := p.CategoryID.UUID
		d.CategoryID = &id
	}
	if p.DayOfMonth != nil {
		v := int(*p.DayOfMonth)
		d.DayOfMonth = &v
	}
	switch {
	case p.NextDueDate == nil:
		d.Status = "ENDED"
	case !p.IsActive:
		d.Status = "PAUSED"
	default:
		d.Status = "ACTIVE"
	}
	return d
}

// ListResponse lists the plans of a space.
type ListResponse struct {
	Items []PlanDTO `json:"items"`
	// DueCount is how many active plans wait for a confirmation today (the sidebar badge).
	DueCount int `json:"dueCount"`
}

// ConfirmResponse is a confirmed occurrence: the updated plan and the transaction it recorded.
type ConfirmResponse struct {
	Plan          PlanDTO   `json:"plan"`
	TransactionID uuid.UUID `json:"transactionId"`
}

// opt is a PATCH field that tells "not sent" from an explicit null.
type opt[T any] struct {
	Set   bool
	Value *T
}

func (o *opt[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}

type createRequest struct {
	Kind       string           `json:"kind" validate:"required,oneof=INCOME EXPENSE"`
	Name       string           `json:"name" validate:"required,max=200"`
	Amount     *decimal.Decimal `json:"amount" validate:"required" swaggertype:"string" example:"5000000"`
	WalletID   uuid.UUID        `json:"walletId" validate:"required"`
	CategoryID *uuid.UUID       `json:"categoryId"`
	Note       *string          `json:"note" validate:"omitempty,max=500"`
	Frequency  string           `json:"frequency" validate:"required,oneof=WEEKLY MONTHLY YEARLY"`
	// DayOfMonth (MONTHLY only, 1 to 31) defaults to the start date's day; a short month runs on its last day.
	DayOfMonth *int `json:"dayOfMonth"`
	// StartDate defaults to the user's today. Occurrences are counted from today at the earliest: a plan never starts with a backlog.
	StartDate *string `json:"startDate" example:"2026-12-25"`
	EndDate   *string `json:"endDate" example:"2027-12-25"`
	IsActive  *bool   `json:"isActive"`
}

type updateRequest struct {
	Kind       *string          `json:"kind" validate:"omitempty,oneof=INCOME EXPENSE"`
	Name       *string          `json:"name" validate:"omitempty,max=200"`
	Amount     *decimal.Decimal `json:"amount" swaggertype:"string"`
	WalletID   *uuid.UUID       `json:"walletId"`
	CategoryID opt[uuid.UUID]   `json:"categoryId" swaggertype:"string"` // null clears it
	Note       opt[string]      `json:"note"`                            // null clears it
	Frequency  *string          `json:"frequency" validate:"omitempty,oneof=WEEKLY MONTHLY YEARLY"`
	DayOfMonth opt[int]         `json:"dayOfMonth"`
	StartDate  *string          `json:"startDate"`
	EndDate    opt[string]      `json:"endDate"` // null clears it
	IsActive   *bool            `json:"isActive"`
}

type confirmRequest struct {
	// Amount overrides the plan's amount for this occurrence only.
	Amount *decimal.Decimal `json:"amount" swaggertype:"string" example:"5200000"`
}

var maxAmount = decimal.New(1, 20)

func parseDay(f map[string]any, field string, s *string) *time.Time {
	if s == nil {
		return nil
	}
	t, err := time.Parse(dayFmt, strings.TrimSpace(*s))
	if err != nil {
		f[field] = "must be a date like 2026-12-25"
		return nil
	}
	return &t
}

// finish validates the assembled state of a plan.
func finish(f map[string]any, in *Input) error {
	in.Name = strings.TrimSpace(in.Name)
	if n := utf8.RuneCountInString(in.Name); n < 1 || n > 60 {
		f["name"] = "must be 1 to 60 characters"
	}
	switch {
	case !in.Amount.IsPositive():
		f["amount"] = "must be greater than 0"
	case !in.Amount.Round(8).Equal(in.Amount):
		f["amount"] = "must have at most 8 decimal places"
	case in.Amount.GreaterThanOrEqual(maxAmount):
		f["amount"] = "is too large"
	}
	if in.Note != nil {
		n := strings.TrimSpace(*in.Note)
		if n == "" {
			in.Note = nil
		} else {
			in.Note = &n
		}
	}
	if in.Frequency == Monthly {
		if in.DayOfMonth == nil {
			d := in.StartDate.Day()
			in.DayOfMonth = &d
		} else if *in.DayOfMonth < 1 || *in.DayOfMonth > 31 {
			f["dayOfMonth"] = "must be between 1 and 31"
		}
	} else {
		in.DayOfMonth = nil
	}
	if in.EndDate != nil && in.EndDate.Before(in.StartDate) {
		f["endDate"] = "must not be before the start date"
	}
	if len(f) == 0 {
		return nil
	}
	return apperror.Validation("Validation failed", f)
}

func userTZ(r *http.Request) *time.Location {
	user, _ := auth.UserFromContext(r.Context())
	if l, err := time.LoadLocation(user.Timezone); err == nil {
		return l
	}
	return time.UTC
}

func planID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return uuid.Nil, errPlanNF
	}
	return id, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// --- handlers --------------------------------------------------------------

// list godoc
//
//	@Summary		List recurring salary and expense plans
//	@Description	Plans waiting for a confirmation come first (by date), ended ones last. `dueCount` is the number of active plans due today in the user's time zone.
//	@Tags			recurring
//	@Security		BearerAuth
//	@Produce		json
//	@Param			spaceId	path		string	true	"Space ID"
//	@Success		200		{object}	ListResponse
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Router			/spaces/{spaceId}/recurring-plans [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	ps, err := h.svc.List(r.Context(), spaces.SpaceIDFromContext(r.Context()))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	today := h.svc.Today(userTZ(r))
	out := ListResponse{Items: make([]PlanDTO, 0, len(ps))}
	for _, p := range ps {
		d := toDTO(p, today)
		if d.IsDue {
			out.DueCount++
		}
		out.Items = append(out.Items, d)
	}
	writeJSON(w, http.StatusOK, out)
}

// create godoc
//
//	@Summary		Create a recurring plan
//	@Description	An INCOME plan (salary) is received into the chosen wallet, an EXPENSE plan is paid from it. Nothing is posted automatically: when a plan is due the user confirms it. `categoryId` must be a category of the same type.
//	@Tags			recurring
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string			true	"Space ID"
//	@Param			body	body		createRequest	true	"Plan"
//	@Success		201		{object}	PlanDTO
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		404		{object}	httpx.ErrorEnvelope	"WALLET_NOT_FOUND, CATEGORY_NOT_FOUND"
//	@Failure		422		{object}	httpx.ErrorEnvelope	"CATEGORY_TYPE_MISMATCH"
//	@Router			/spaces/{spaceId}/recurring-plans [post]
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	req, err := httpx.DecodeAndValidate[createRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	loc := userTZ(r)
	today := h.svc.Today(loc)
	f := map[string]any{}
	in := Input{
		Kind: req.Kind, Name: req.Name, Amount: *req.Amount, WalletID: req.WalletID, CategoryID: req.CategoryID, Note: req.Note,
		Frequency: req.Frequency, DayOfMonth: req.DayOfMonth, StartDate: today, IsActive: req.IsActive == nil || *req.IsActive,
	}
	if sd := parseDay(f, "startDate", req.StartDate); sd != nil {
		in.StartDate = *sd
	}
	in.EndDate = parseDay(f, "endDate", req.EndDate)
	if err := finish(f, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, err := h.svc.Create(r.Context(), spaces.SpaceIDFromContext(r.Context()), user.ID, in, today)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toDTO(p, today))
}

// get godoc
//
//	@Summary	Get a recurring plan
//	@Tags		recurring
//	@Security	BearerAuth
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Param		id		path		string	true	"Plan ID"
//	@Success	200		{object}	PlanDTO
//	@Failure	404		{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/recurring-plans/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	id, err := planID(r)
	var p Plan
	if err == nil {
		p, err = h.svc.Get(r.Context(), spaces.SpaceIDFromContext(r.Context()), id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(p, h.svc.Today(userTZ(r))))
}

// update godoc
//
//	@Summary		Update a recurring plan
//	@Description	Send only the fields to change; `categoryId`, `note` and `endDate` accept null to clear. Changing the schedule, or resuming a paused plan (`isActive: true`), restarts counting from today, so the occurrences missed while paused are not owed.
//	@Tags			recurring
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string			true	"Space ID"
//	@Param			id		path		string			true	"Plan ID"
//	@Param			body	body		updateRequest	true	"Fields to change"
//	@Success		200		{object}	PlanDTO
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Failure		422		{object}	httpx.ErrorEnvelope
//	@Router			/spaces/{spaceId}/recurring-plans/{id} [patch]
func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	id, err := planID(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req, err := httpx.DecodeAndValidate[updateRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	today := h.svc.Today(userTZ(r))
	p, err := h.svc.Update(r.Context(), spaces.SpaceIDFromContext(r.Context()), id, func(in Input) (Input, error) {
		f := map[string]any{}
		if req.Kind != nil {
			in.Kind = *req.Kind
		}
		if req.Name != nil {
			in.Name = *req.Name
		}
		if req.Amount != nil {
			in.Amount = *req.Amount
		}
		if req.WalletID != nil {
			in.WalletID = *req.WalletID
		}
		if req.CategoryID.Set {
			in.CategoryID = req.CategoryID.Value
		}
		if req.Note.Set {
			in.Note = req.Note.Value
		}
		if req.Frequency != nil {
			in.Frequency = *req.Frequency
		}
		if req.DayOfMonth.Set {
			in.DayOfMonth = req.DayOfMonth.Value
		}
		if sd := parseDay(f, "startDate", req.StartDate); sd != nil {
			in.StartDate = *sd
		}
		if req.EndDate.Set {
			in.EndDate = parseDay(f, "endDate", req.EndDate.Value)
		}
		if req.IsActive != nil {
			in.IsActive = *req.IsActive
		}
		return in, finish(f, &in)
	}, today)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(p, today))
}

// delete godoc
//
//	@Summary		Delete a recurring plan
//	@Description	Transactions the plan already posted stay.
//	@Tags			recurring
//	@Security		BearerAuth
//	@Param			spaceId	path	string	true	"Space ID"
//	@Param			id		path	string	true	"Plan ID"
//	@Success		204
//	@Failure		404	{object}	httpx.ErrorEnvelope
//	@Router			/spaces/{spaceId}/recurring-plans/{id} [delete]
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	id, err := planID(r)
	if err == nil {
		err = h.svc.Delete(r.Context(), spaces.SpaceIDFromContext(r.Context()), id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// confirm godoc
//
//	@Summary		Confirm a due occurrence
//	@Description	Records the occurrence as a real INCOME or EXPENSE transaction on the plan's wallet (dated on its due day) and moves the plan to its next date. Send `{}` to use the plan's amount, or `{"amount": "..."}` to override it for this occurrence only. Refused when the plan is paused (RECURRING_PLAN_PAUSED), has ended (RECURRING_PLAN_ENDED) or is not due yet (RECURRING_NOT_DUE).
//	@Tags			recurring
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string			true	"Space ID"
//	@Param			id		path		string			true	"Plan ID"
//	@Param			body	body		confirmRequest	true	"Optional amount override"
//	@Success		200		{object}	ConfirmResponse
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		404		{object}	httpx.ErrorEnvelope	"RECURRING_PLAN_NOT_FOUND, WALLET_NOT_FOUND"
//	@Failure		422		{object}	httpx.ErrorEnvelope
//	@Router			/spaces/{spaceId}/recurring-plans/{id}/confirm [post]
func (h *Handler) confirm(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := planID(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req, err := httpx.DecodeAndValidate[confirmRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if a := req.Amount; a != nil {
		f := map[string]any{}
		switch {
		case !a.IsPositive():
			f["amount"] = "must be greater than 0"
		case !a.Round(8).Equal(*a):
			f["amount"] = "must have at most 8 decimal places"
		case a.GreaterThanOrEqual(maxAmount):
			f["amount"] = "is too large"
		}
		if len(f) > 0 {
			httpx.WriteError(w, r, apperror.Validation("Validation failed", f))
			return
		}
	}
	loc := userTZ(r)
	p, txID, err := h.svc.Confirm(r.Context(), spaces.SpaceIDFromContext(r.Context()), user.ID, id, req.Amount, loc)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ConfirmResponse{Plan: toDTO(p, h.svc.Today(loc)), TransactionID: txID})
}

// skip godoc
//
//	@Summary		Skip the next occurrence
//	@Description	Moves an active plan past its next occurrence without recording anything (a month without rent, a missed salary).
//	@Tags			recurring
//	@Security		BearerAuth
//	@Produce		json
//	@Param			spaceId	path		string	true	"Space ID"
//	@Param			id		path		string	true	"Plan ID"
//	@Success		200		{object}	PlanDTO
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Failure		422		{object}	httpx.ErrorEnvelope	"RECURRING_PLAN_PAUSED, RECURRING_PLAN_ENDED"
//	@Router			/spaces/{spaceId}/recurring-plans/{id}/skip [post]
func (h *Handler) skip(w http.ResponseWriter, r *http.Request) {
	id, err := planID(r)
	var p Plan
	if err == nil {
		p, err = h.svc.Skip(r.Context(), spaces.SpaceIDFromContext(r.Context()), id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(p, h.svc.Today(userTZ(r))))
}
