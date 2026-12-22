package manualassets

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/auth"
	"github.com/JonathanRainee/hzzt/internal/currency"
	"github.com/JonathanRainee/hzzt/internal/db/sqlc"
	"github.com/JonathanRainee/hzzt/internal/platform/apperror"
	"github.com/JonathanRainee/hzzt/internal/platform/httpx"
	"github.com/JonathanRainee/hzzt/internal/platform/money"
	"github.com/JonathanRainee/hzzt/internal/spaces"
	"github.com/JonathanRainee/hzzt/internal/transactions"
)

// Handler exposes the manual asset endpoints.
type Handler struct {
	svc    *Service
	auth   *auth.Service
	spaces *spaces.Service
}

// NewHandler creates the HTTP layer.
func NewHandler(svc *Service, authSvc *auth.Service, spacesSvc *spaces.Service) *Handler {
	return &Handler{svc: svc, auth: authSvc, spaces: spacesSvc}
}

// Mount registers the routes on r (the /api/v1 router). Any space member may
// manage assets. Space routes carry the full path because the spaces handler
// owns the /spaces/{spaceId} mount point.
func (h *Handler) Mount(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(h.auth.Middleware, h.spaces.Middleware)
		const p = "/spaces/{spaceId}/manual-assets"
		r.Get(p, h.list)
		r.Post(p, h.create)
		r.Get(p+"/{id}", h.get)
		r.Patch(p+"/{id}", h.update)
		r.Delete(p+"/{id}", h.delete)
		r.Post(p+"/{id}/settlements", h.settle)
		r.Delete(p+"/{id}/settlements/{txnId}", h.deleteSettlement)
		r.Delete(p+"/{id}/value-changes/{changeId}", h.revertValueChange)
		r.Get(p+"/{id}/transactions", h.transactions)
		r.Post(p+"/{id}/transactions", h.addTransaction)
		r.Delete(p+"/{id}/transactions/{txId}", h.deleteTransaction)
	})
}

// --- DTOs ------------------------------------------------------------------

// ValueChangeDTO is one entry of an asset's value history.
type ValueChangeDTO struct {
	ID uuid.UUID `json:"id"`
	// CanRevert is true for the newest value change (undo it with DELETE .../value-changes/{id}) and for a settlement entry whose settlement still exists (undo it with the settlement delete). The entry that created the asset can never be reverted, and a TRANSACTION entry is undone by deleting its purchase or sale (DELETE .../transactions/{txId}).
	CanRevert     bool         `json:"canRevert"`
	PreviousValue money.Amount `json:"previousValue" swaggertype:"string"`
	NewValue      money.Amount `json:"newValue" swaggertype:"string"`
	Reason        string       `json:"reason" enums:"MANUAL,SETTLEMENT,TRANSACTION"`
	TransactionID *uuid.UUID   `json:"transactionId"`
	// AssetTransactionID is the purchase or sale behind a TRANSACTION entry (null once it is deleted).
	AssetTransactionID *uuid.UUID `json:"assetTransactionId"`
	ChangedAt          time.Time  `json:"changedAt"`
}

// AssetDTO is the public representation of a manual asset.
type AssetDTO struct {
	ID               uuid.UUID    `json:"id"`
	Kind             string       `json:"kind" enums:"FIXED_ASSET,RECEIVABLE,LIABILITY"`
	Name             string       `json:"name"`
	Icon             string       `json:"icon"`
	Currency         string       `json:"currency" example:"IDR"`
	CurrentValue     money.Amount `json:"currentValue" swaggertype:"string" example:"500.00"` // in the asset's currency (IDR and JPY: no decimals, others 2); a liability's outstanding amount
	CounterpartyName *string      `json:"counterpartyName"`
	DueDate          *string      `json:"dueDate" example:"2026-12-31"`
	Note             *string      `json:"note"`
	// CostBasis, UnrealizedGain (currentValue − costBasis) and RealizedGain (the gain of the sales) are set for fixed assets only.
	CostBasis      *money.Amount    `json:"costBasis,omitempty" swaggertype:"string"`
	UnrealizedGain *money.Amount    `json:"unrealizedGain,omitempty" swaggertype:"string"`
	RealizedGain   *money.Amount    `json:"realizedGain,omitempty" swaggertype:"string"`
	History        []ValueChangeDTO `json:"history,omitempty"` // detail only, newest first
	// LentFrom is the wallet a receivable was lent from; null for other kinds and for receivables created before wallets were asked.
	LentFrom  *LenderDTO `json:"lentFrom"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// LenderDTO is the wallet money was lent from.
type LenderDTO struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Icon string    `json:"icon"`
}

func toDTO(a Asset) AssetDTO {
	d := AssetDTO{
		ID: a.ID, Kind: a.Kind, Name: a.Name, Icon: a.Icon, Currency: strings.TrimSpace(a.Currency), CurrentValue: money.NewAmount(a.CurrentValue, a.Currency),
		CounterpartyName: a.CounterpartyName, Note: a.Note, CreatedAt: a.CreatedAt.UTC(), UpdatedAt: a.UpdatedAt.UTC(),
	}
	if a.DueDate != nil {
		s := a.DueDate.Format("2006-01-02")
		d.DueDate = &s
	}
	if a.LentFrom != nil {
		d.LentFrom = &LenderDTO{ID: a.LentFrom.ID, Name: a.LentFrom.Name, Icon: a.LentFrom.Icon}
	}
	if a.Kind == KindFixedAsset {
		cb, ug, rg := money.NewAmount(a.CostBasis, a.Currency), money.NewAmount(a.CurrentValue.Sub(a.CostBasis), a.Currency), money.NewAmount(a.RealizedGain, a.Currency)
		d.CostBasis, d.UnrealizedGain, d.RealizedGain = &cb, &ug, &rg
	}
	for i, h := range a.History {
		c := ValueChangeDTO{ID: h.ID, CanRevert: canRevert(a.History, i), PreviousValue: money.NewAmount(h.PreviousValue, a.Currency), NewValue: money.NewAmount(h.NewValue, a.Currency), Reason: h.Reason, ChangedAt: h.ChangedAt.UTC()}
		if h.TransactionID.Valid {
			id := h.TransactionID.UUID
			c.TransactionID = &id
		}
		if h.AssetTransactionID.Valid {
			id := h.AssetTransactionID.UUID
			c.AssetTransactionID = &id
		}
		d.History = append(d.History, c)
	}
	return d
}

// canRevert says whether history[i] (newest first) can be undone: the newest manual change, or a settlement entry that still
// has its settlement. The oldest manual entry is the creation of the asset.
func canRevert(history []sqlc.ManualAssetValueChange, i int) bool {
	h := history[i]
	if h.Reason == ReasonSettlement {
		return h.TransactionID.Valid
	}
	if h.Reason == ReasonTransaction {
		return false
	}
	return i == 0 && i != len(history)-1
}

// ListResponse lists assets with their converted totals per kind.
type ListResponse struct {
	Items  []AssetDTO                          `json:"items"`
	Totals map[string]currency.AggregateResult `json:"totals"`
}

type createRequest struct {
	Kind             string           `json:"kind" validate:"required,oneof=FIXED_ASSET RECEIVABLE LIABILITY"`
	Name             string           `json:"name" validate:"required,min=1,max=120"`
	Icon             *string          `json:"icon" validate:"omitempty,max=64"`
	Currency         *string          `json:"currency" validate:"omitempty,max=8"`
	CurrentValue     *decimal.Decimal `json:"currentValue" validate:"required" swaggertype:"string" example:"500"`
	CounterpartyName *string          `json:"counterpartyName" validate:"omitempty,max=120"`
	DueDate          *string          `json:"dueDate" validate:"omitempty,max=10" example:"2026-12-31"`
	// WalletID is the wallet the money is lent from; required for a RECEIVABLE (the amount is deducted from it), ignored otherwise.
	WalletID *uuid.UUID `json:"walletId"`
	// EstimatedAnnualChangePct is removed: accepted and ignored for one release (old clients).
	// Deprecated: remove next release.
	EstimatedAnnualChangePct json.RawMessage `json:"estimatedAnnualChangePct,omitempty" swaggerignore:"true"`
	Note                     *string         `json:"note" validate:"omitempty,max=2000"`
}

type nullable[T any] struct {
	Set   bool
	Value *T
}

func (n *nullable[T]) UnmarshalJSON(b []byte) error {
	n.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

type updateRequest struct {
	Name             *string          `json:"name" validate:"omitempty,min=1,max=120"`
	Icon             *string          `json:"icon" validate:"omitempty,max=64"`
	Currency         *string          `json:"currency" validate:"omitempty,max=8"`
	CurrentValue     *decimal.Decimal `json:"currentValue" swaggertype:"string"`
	CounterpartyName nullable[string] `json:"counterpartyName" swaggertype:"string"`
	DueDate          nullable[string] `json:"dueDate" swaggertype:"string"`
	// EstimatedAnnualChangePct is removed: accepted and ignored for one release (old clients).
	// Deprecated: remove next release.
	EstimatedAnnualChangePct json.RawMessage  `json:"estimatedAnnualChangePct,omitempty" swaggerignore:"true"`
	Note                     nullable[string] `json:"note" swaggertype:"string"`
}

type settleRequest struct {
	WalletID   uuid.UUID        `json:"walletId" validate:"required"`
	Amount     *decimal.Decimal `json:"amount" validate:"required" swaggertype:"string" example:"200"`
	OccurredAt *time.Time       `json:"occurredAt"`
	Note       *string          `json:"note" validate:"omitempty,max=1000"`
}

// SettleResponse is the settlement transaction and the asset after it.
type SettleResponse struct {
	Transaction transactions.TransactionDTO `json:"transaction"`
	Asset       AssetDTO                    `json:"asset"`
}

var defaultIcons = map[string]string{KindFixedAsset: "🏠", KindReceivable: "🤝", KindLiability: "💳"}

var maxAmount = decimal.New(1, 20)

func fieldsErr(f map[string]any) error {
	if len(f) == 0 {
		return nil
	}
	return apperror.Validation("Validation failed", f)
}

func checkValue(f map[string]any, field string, d *decimal.Decimal, positive bool) {
	switch {
	case d == nil:
	case d.IsNegative():
		f[field] = "must not be negative"
	case positive && !d.IsPositive():
		f[field] = "must be greater than 0"
	case !d.Round(8).Equal(*d):
		f[field] = "must have at most 8 decimal places"
	case d.GreaterThanOrEqual(maxAmount):
		f[field] = "is too large"
	}
}

func cleanName(f map[string]any, n *string) *string {
	if n == nil {
		return nil
	}
	v := strings.TrimSpace(*n)
	if v == "" || utf8.RuneCountInString(v) > 60 {
		f["name"] = "must be 1 to 60 characters"
	}
	return &v
}

func cleanIcon(f map[string]any, i *string) *string {
	if i == nil {
		return nil
	}
	v := strings.TrimSpace(*i)
	if v == "" || utf8.RuneCountInString(v) > 16 {
		f["icon"] = "must be an emoji (1 to 16 characters)"
	}
	return &v
}

func cleanCurrency(f map[string]any, c *string) *string {
	if c == nil {
		return nil
	}
	v := strings.ToUpper(strings.TrimSpace(*c))
	if !money.IsSupportedCurrency(v) {
		f["currency"] = "must be a supported ISO 4217 currency code"
	}
	return &v
}

func cleanText(f map[string]any, field string, s *string, max int) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	if utf8.RuneCountInString(v) > max {
		f[field] = "is too long"
	}
	if v == "" {
		return nil
	}
	return &v
}

func parseDate(f map[string]any, field string, s *string) *time.Time {
	if s == nil {
		return nil
	}
	t, err := time.Parse("2006-01-02", strings.TrimSpace(*s))
	if err != nil {
		f[field] = "must be a date like 2026-12-31"
		return nil
	}
	return &t
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func assetID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return uuid.Nil, errAssetNF
	}
	return id, nil
}

// --- handlers --------------------------------------------------------------

// list godoc
//
//	@Summary		List fixed assets, money owed and debt
//	@Description	`totals` converts each kind to the space base currency; items without a usable FX rate are left out and reported in that kind's `warnings`.
//	@Tags			manual-assets
//	@Security		BearerAuth
//	@Produce		json
//	@Param			spaceId	path		string	true	"Space ID"
//	@Param			kind	query		string	false	"FIXED_ASSET, RECEIVABLE or LIABILITY"
//	@Param			status	query		string	false	"PAID (nothing outstanding) or UNPAID; `totals` then cover the filtered items"
//	@Param			walletId	query	string	false	"Only receivables lent from this wallet"
//	@Success		200		{object}	ListResponse
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Router			/spaces/{spaceId}/manual-assets [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	kind := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("kind")))
	if kind != "" && kind != KindFixedAsset && kind != KindReceivable && kind != KindLiability {
		httpx.WriteError(w, r, apperror.Validation("Validation failed", map[string]any{"kind": "must be one of: FIXED_ASSET RECEIVABLE LIABILITY"}))
		return
	}
	f := ListFilter{Kind: kind, Status: strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))}
	bad := map[string]any{}
	if f.Status != "" && f.Status != "PAID" && f.Status != "UNPAID" {
		bad["status"] = "must be one of: PAID UNPAID"
	}
	if wid := strings.TrimSpace(r.URL.Query().Get("walletId")); wid != "" {
		id, perr := uuid.Parse(wid)
		if perr != nil {
			bad["walletId"] = "must be a valid id"
		}
		f.WalletID = id
	}
	if len(bad) > 0 {
		httpx.WriteError(w, r, apperror.Validation("Validation failed", bad))
		return
	}
	res, err := h.svc.List(r.Context(), spaces.SpaceIDFromContext(r.Context()), f)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := ListResponse{Items: make([]AssetDTO, 0, len(res.Items)), Totals: res.Totals}
	for _, a := range res.Items {
		out.Items = append(out.Items, toDTO(a))
	}
	writeJSON(w, http.StatusOK, out)
}

// create godoc
//
//	@Summary		Create a fixed asset, a receivable (money owed to me) or a liability (debt)
//	@Description	For a liability `currentValue` is the outstanding amount. A receivable needs `walletId`: the lent amount is deducted from that wallet by an outgoing transaction (systemKey RECEIVABLE_LENT); the wallet must use the asset's currency (422 SETTLEMENT_CURRENCY_MISMATCH).
//	@Tags			manual-assets
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string			true	"Space ID"
//	@Param			body	body		createRequest	true	"Asset"
//	@Success		201		{object}	AssetDTO
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Router			/spaces/{spaceId}/manual-assets [post]
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	sp, _ := spaces.SpaceFromContext(r.Context())
	req, err := httpx.DecodeAndValidate[createRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	f := map[string]any{}
	in := CreateInput{Kind: req.Kind, Name: *cleanName(f, &req.Name), CurrentValue: *req.CurrentValue}
	if i := cleanIcon(f, req.Icon); i != nil {
		in.Icon = *i
	} else {
		in.Icon = defaultIcons[req.Kind]
	}
	if c := cleanCurrency(f, req.Currency); c != nil {
		in.Currency = *c
	}
	checkValue(f, "currentValue", req.CurrentValue, false)
	in.Counterparty = cleanText(f, "counterpartyName", req.CounterpartyName, 60)
	in.Note = cleanText(f, "note", req.Note, 1000)
	in.DueDate = parseDate(f, "dueDate", req.DueDate)
	if req.Kind == KindReceivable {
		if req.WalletID == nil || *req.WalletID == uuid.Nil {
			f["walletId"] = "is required: the wallet the money is lent from"
		} else {
			in.WalletID = *req.WalletID
		}
	}
	if len(req.EstimatedAnnualChangePct) > 0 {
		log.Warn().Str("where", "create").Msg("deprecated request field ignored: estimatedAnnualChangePct")
	}
	if err := fieldsErr(f); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	a, err := h.svc.Create(r.Context(), sp, user.ID, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toDTO(a))
}

// get godoc
//
//	@Summary	Get an asset with its value history
//	@Tags		manual-assets
//	@Security	BearerAuth
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Param		id		path		string	true	"Asset ID"
//	@Success	200		{object}	AssetDTO
//	@Failure	404		{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/manual-assets/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	id, err := assetID(r)
	var a Asset
	if err == nil {
		a, err = h.svc.Get(r.Context(), spaces.SpaceIDFromContext(r.Context()), id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(a))
}

// update godoc
//
//	@Summary		Update an asset
//	@Description	Changing `currentValue` is recorded in the value history. `counterpartyName`, `dueDate` and `note` accept null to clear. The currency can only change while the asset has no settlements (MANUAL_ASSET_CURRENCY_LOCKED).
//	@Tags			manual-assets
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string			true	"Space ID"
//	@Param			id		path		string			true	"Asset ID"
//	@Param			body	body		updateRequest	true	"Fields to change"
//	@Success		200		{object}	AssetDTO
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Failure		422		{object}	httpx.ErrorEnvelope	"MANUAL_ASSET_CURRENCY_LOCKED"
//	@Router			/spaces/{spaceId}/manual-assets/{id} [patch]
func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	id, err := assetID(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req, err := httpx.DecodeAndValidate[updateRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	f := map[string]any{}
	in := UpdateInput{Name: cleanName(f, req.Name), Icon: cleanIcon(f, req.Icon), Currency: cleanCurrency(f, req.Currency), CurrentValue: req.CurrentValue}
	checkValue(f, "currentValue", req.CurrentValue, false)
	if req.CounterpartyName.Set {
		in.Counterparty = Optional[string]{Set: true, Value: cleanText(f, "counterpartyName", req.CounterpartyName.Value, 60)}
	}
	if req.Note.Set {
		in.Note = Optional[string]{Set: true, Value: cleanText(f, "note", req.Note.Value, 1000)}
	}
	if req.DueDate.Set {
		in.DueDate = Optional[time.Time]{Set: true, Value: parseDate(f, "dueDate", req.DueDate.Value)}
	}
	if len(req.EstimatedAnnualChangePct) > 0 {
		log.Warn().Str("where", "patch").Msg("deprecated request field ignored: estimatedAnnualChangePct")
	}
	if err := fieldsErr(f); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	a, err := h.svc.Update(r.Context(), spaces.SpaceIDFromContext(r.Context()), id, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(a))
}

// delete godoc
//
//	@Summary	Delete an asset (soft delete; its settlements are kept for history)
//	@Tags		manual-assets
//	@Security	BearerAuth
//	@Param		spaceId	path	string	true	"Space ID"
//	@Param		id		path	string	true	"Asset ID"
//	@Success	204
//	@Failure	404	{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/manual-assets/{id} [delete]
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	id, err := assetID(r)
	if err == nil {
		err = h.svc.Delete(r.Context(), spaces.SpaceIDFromContext(r.Context()), id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// settle godoc
//
//	@Summary		Settle money owed or pay down a debt through a wallet
//	@Description	RECEIVABLE: the wallet is credited and the amount owed goes down (money received back). LIABILITY: the wallet is debited and the outstanding amount goes down (a debt payment). Recorded as a TRANSFER transaction tied to the asset. The wallet must use the asset's currency (422 SETTLEMENT_CURRENCY_MISMATCH) and the amount must not exceed the current value (422 SETTLEMENT_EXCEEDS_BALANCE). Fixed assets cannot be settled.
//	@Tags			manual-assets
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string			true	"Space ID"
//	@Param			id		path		string			true	"Asset ID"
//	@Param			body	body		settleRequest	true	"Settlement"
//	@Success		201		{object}	SettleResponse
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Failure		422		{object}	httpx.ErrorEnvelope	"SETTLEMENT_EXCEEDS_BALANCE / SETTLEMENT_CURRENCY_MISMATCH / SETTLEMENT_NOT_SUPPORTED"
//	@Router			/spaces/{spaceId}/manual-assets/{id}/settlements [post]
func (h *Handler) settle(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := assetID(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req, err := httpx.DecodeAndValidate[settleRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	f := map[string]any{}
	checkValue(f, "amount", req.Amount, true)
	if err := fieldsErr(f); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.svc.Settle(r.Context(), spaces.SpaceIDFromContext(r.Context()), user.ID, id, SettleInput{
		WalletID: req.WalletID, Amount: *req.Amount, OccurredAt: req.OccurredAt, Note: req.Note,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, SettleResponse{Transaction: transactions.ToDTO(res.Transaction), Asset: toDTO(res.Asset)})
}

// deleteSettlement godoc
//
//	@Summary	Reverse a settlement: the wallet effect is undone and the asset's value goes back up
//	@Tags		manual-assets
//	@Security	BearerAuth
//	@Param		spaceId	path	string	true	"Space ID"
//	@Param		id		path	string	true	"Asset ID"
//	@Param		txnId	path	string	true	"Settlement transaction ID"
//	@Success	204
//	@Failure	404	{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/manual-assets/{id}/settlements/{txnId} [delete]
func (h *Handler) deleteSettlement(w http.ResponseWriter, r *http.Request) {
	spaceID := spaces.SpaceIDFromContext(r.Context())
	aid, err := assetID(r)
	var tid uuid.UUID
	if err == nil {
		tid, err = uuid.Parse(chi.URLParam(r, "txnId"))
		if err != nil {
			err = apperror.New(http.StatusNotFound, transactions.CodeTransactionNotFound, "Transaction not found")
		}
	}
	if err == nil {
		err = h.svc.DeleteSettlement(r.Context(), spaceID, aid, tid)
		if errors.Is(err, ErrNotASettlement) {
			err = apperror.New(http.StatusNotFound, transactions.CodeTransactionNotFound, "Settlement not found")
		}
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// revertValueChange godoc
//
//	@Summary		Undo the newest value change of an asset
//	@Description	Sets the value back to the entry's previous value, removes the entry and answers the asset (with its history). Only the newest entry can be reverted (409 VALUE_CHANGED_SINCE otherwise): value changes are plain overwrites and a later change stores its own previous value. A settlement entry answers 409 USE_SETTLEMENT_DELETE with `details.transactionId`; send that to DELETE .../settlements/{txnId}. The entry that created the asset answers 422 CANNOT_REVERT_INITIAL_VALUE. `history[].canRevert` says which entries can be reverted.
//	@Tags			manual-assets
//	@Security		BearerAuth
//	@Produce		json
//	@Param			spaceId		path		string	true	"Space ID"
//	@Param			id			path		string	true	"Asset ID"
//	@Param			changeId	path		string	true	"Value change ID (history[].id)"
//	@Success		200			{object}	AssetDTO
//	@Failure		404			{object}	httpx.ErrorEnvelope	"MANUAL_ASSET_NOT_FOUND, VALUE_CHANGE_NOT_FOUND"
//	@Failure		409			{object}	httpx.ErrorEnvelope	"VALUE_CHANGED_SINCE, USE_SETTLEMENT_DELETE"
//	@Failure		422			{object}	httpx.ErrorEnvelope	"CANNOT_REVERT_INITIAL_VALUE"
//	@Router			/spaces/{spaceId}/manual-assets/{id}/value-changes/{changeId} [delete]
func (h *Handler) revertValueChange(w http.ResponseWriter, r *http.Request) {
	aid, err := assetID(r)
	var cid uuid.UUID
	if err == nil {
		cid, err = uuid.Parse(chi.URLParam(r, "changeId"))
		if err != nil {
			err = apperror.New(http.StatusNotFound, CodeValueChangeNotFound, "Value change not found")
		}
	}
	var a Asset
	if err == nil {
		a, err = h.svc.RevertValueChange(r.Context(), spaces.SpaceIDFromContext(r.Context()), aid, cid)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(a))
}

// --- fixed asset purchases and sales ------------------------------------------------

type txRequest struct {
	Kind       string           `json:"kind" validate:"required,oneof=BUY SELL"`
	OccurredOn string           `json:"occurredOn" validate:"required,max=10" example:"2026-12-01"`
	Amount     *decimal.Decimal `json:"amount" validate:"required" swaggertype:"string" example:"1500"`
	ValueSold  *decimal.Decimal `json:"valueSold" swaggertype:"string" example:"1000"`
	Note       *string          `json:"note" validate:"omitempty,max=2000"`
}

// TransactionDTO is a purchase or sale of a fixed asset.
type TransactionDTO struct {
	ID         uuid.UUID    `json:"id"`
	Kind       string       `json:"kind" enums:"BUY,SELL"`
	OccurredOn string       `json:"occurredOn" example:"2026-12-01"`
	Amount     money.Amount `json:"amount" swaggertype:"string"` // paid (BUY) or received (SELL)
	// ValueSold, CostRemoved and RealizedGain are set for a SELL only.
	ValueSold    *money.Amount `json:"valueSold" swaggertype:"string"`
	CostRemoved  *money.Amount `json:"costRemoved" swaggertype:"string"`
	RealizedGain *money.Amount `json:"realizedGain" swaggertype:"string"`
	Note         *string       `json:"note"`
	CreatedAt    time.Time     `json:"createdAt"`
	// CanDelete is true for the transaction behind the asset's newest value change.
	CanDelete bool `json:"canDelete"`
}

// TransactionListResponse lists the purchases and sales of a fixed asset, newest first.
type TransactionListResponse struct {
	Currency string           `json:"currency" example:"IDR"`
	Items    []TransactionDTO `json:"items"`
}

// TransactionResponse is the new transaction and the asset after it.
type TransactionResponse struct {
	Transaction TransactionDTO `json:"transaction"`
	Asset       AssetDTO       `json:"asset"`
}

func toTxDTO(t sqlc.ManualAssetTransaction, cur string, deletable uuid.NullUUID) TransactionDTO {
	opt := func(d decimal.NullDecimal) *money.Amount {
		if !d.Valid {
			return nil
		}
		a := money.NewAmount(d.Decimal, cur)
		return &a
	}
	return TransactionDTO{
		ID: t.ID, Kind: t.Kind, OccurredOn: t.OccurredOn.Format("2006-01-02"), Amount: money.NewAmount(t.Amount, cur),
		ValueSold: opt(t.ValueSold), CostRemoved: opt(t.CostRemoved), RealizedGain: opt(t.RealizedGain),
		Note: t.Note, CreatedAt: t.CreatedAt.UTC(), CanDelete: deletable.Valid && deletable.UUID == t.ID,
	}
}

// transactions godoc
//
//	@Summary		Purchases and sales of a fixed asset
//	@Description	Newest first. Fixed assets only (422 ASSET_TRANSACTION_NOT_SUPPORTED). `canDelete` marks the one transaction that can be deleted now.
//	@Tags			manual-assets
//	@Security		BearerAuth
//	@Produce		json
//	@Param			spaceId	path		string	true	"Space ID"
//	@Param			id		path		string	true	"Asset ID"
//	@Success		200		{object}	TransactionListResponse
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Failure		422		{object}	httpx.ErrorEnvelope	"ASSET_TRANSACTION_NOT_SUPPORTED"
//	@Router			/spaces/{spaceId}/manual-assets/{id}/transactions [get]
func (h *Handler) transactions(w http.ResponseWriter, r *http.Request) {
	spaceID := spaces.SpaceIDFromContext(r.Context())
	id, err := assetID(r)
	var a Asset
	var res TxList
	if err == nil {
		if a, err = h.svc.Get(r.Context(), spaceID, id); err == nil {
			res, err = h.svc.Transactions(r.Context(), spaceID, id)
		}
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	cur := strings.TrimSpace(a.Currency)
	out := TransactionListResponse{Currency: cur, Items: make([]TransactionDTO, 0, len(res.Items))}
	for _, t := range res.Items {
		out.Items = append(out.Items, toTxDTO(t, cur, res.DeletableID))
	}
	writeJSON(w, http.StatusOK, out)
}

// addTransaction godoc
//
//	@Summary		Record a purchase or a sale of a fixed asset (no wallet moves)
//	@Description	BUY: `amount` is what was paid; the asset's cost basis and `currentValue` both go up by it. SELL: `amount` is what was received and `valueSold` the part of the current value that leaves (the whole value for a full sale, at most `currentValue`); the cost basis goes down in proportion, and `realizedGain` = amount − the cost that left. Both are written to the value history as a TRANSACTION entry. Purchases and sales count as money put in or taken out (not market change) in the net-worth history. Fixed assets only; `occurredOn` must not be in the future.
//	@Tags			manual-assets
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string		true	"Space ID"
//	@Param			id		path		string		true	"Asset ID"
//	@Param			body	body		txRequest	true	"Purchase or sale"
//	@Success		201		{object}	TransactionResponse
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Failure		422		{object}	httpx.ErrorEnvelope	"ASSET_TRANSACTION_NOT_SUPPORTED, SELL_EXCEEDS_VALUE"
//	@Router			/spaces/{spaceId}/manual-assets/{id}/transactions [post]
func (h *Handler) addTransaction(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := assetID(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req, err := httpx.DecodeAndValidate[txRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	f := map[string]any{}
	on := parseDate(f, "occurredOn", &req.OccurredOn)
	if on != nil && on.After(h.svc.now().UTC().Add(24*time.Hour)) {
		f["occurredOn"] = "must not be in the future"
	}
	checkValue(f, "amount", req.Amount, req.Kind == TxBuy)
	checkValue(f, "valueSold", req.ValueSold, true)
	note := cleanText(f, "note", req.Note, 1000)
	switch {
	case req.Kind == TxSell && req.ValueSold == nil:
		f["valueSold"] = "is required for a sale"
	case req.Kind == TxBuy && req.ValueSold != nil:
		f["valueSold"] = "is only for a sale"
	}
	if err := fieldsErr(f); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	spaceID := spaces.SpaceIDFromContext(r.Context())
	t, a, err := h.svc.AddTransaction(r.Context(), spaceID, user.ID, id, TxInput{
		Kind: req.Kind, OccurredOn: *on, Amount: *req.Amount, ValueSold: req.ValueSold, Note: note,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, TransactionResponse{Transaction: toTxDTO(t, strings.TrimSpace(a.Currency), uuid.NullUUID{UUID: t.ID, Valid: true}), Asset: toDTO(a)})
}

// deleteTransaction godoc
//
//	@Summary		Undo a purchase or sale of a fixed asset
//	@Description	Value and cost basis go back as they were and the value-history entry is removed. Only the transaction behind the newest value change can be deleted (409 VALUE_CHANGED_SINCE otherwise); see `canDelete`. Answers the asset.
//	@Tags			manual-assets
//	@Security		BearerAuth
//	@Produce		json
//	@Param			spaceId	path		string	true	"Space ID"
//	@Param			id		path		string	true	"Asset ID"
//	@Param			txId	path		string	true	"Transaction ID"
//	@Success		200		{object}	AssetDTO
//	@Failure		404		{object}	httpx.ErrorEnvelope	"MANUAL_ASSET_NOT_FOUND, ASSET_TRANSACTION_NOT_FOUND"
//	@Failure		409		{object}	httpx.ErrorEnvelope	"VALUE_CHANGED_SINCE"
//	@Router			/spaces/{spaceId}/manual-assets/{id}/transactions/{txId} [delete]
func (h *Handler) deleteTransaction(w http.ResponseWriter, r *http.Request) {
	aid, err := assetID(r)
	var tid uuid.UUID
	if err == nil {
		if tid, err = uuid.Parse(chi.URLParam(r, "txId")); err != nil {
			err = errTxNF
		}
	}
	var a Asset
	if err == nil {
		a, err = h.svc.DeleteTransaction(r.Context(), spaces.SpaceIDFromContext(r.Context()), aid, tid)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(a))
}
