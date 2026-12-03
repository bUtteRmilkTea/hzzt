package investmentaccounts

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/auth"
	"github.com/JonathanRainee/hzzt/internal/db/sqlc"
	"github.com/JonathanRainee/hzzt/internal/platform/apperror"
	"github.com/JonathanRainee/hzzt/internal/platform/httpx"
	"github.com/JonathanRainee/hzzt/internal/platform/money"
	"github.com/JonathanRainee/hzzt/internal/spaces"
)

// Handler exposes the investment-account endpoints.
type Handler struct {
	svc    *Service
	auth   *auth.Service
	spaces *spaces.Service
}

// NewHandler creates the HTTP layer.
func NewHandler(svc *Service, authSvc *auth.Service, spacesSvc *spaces.Service) *Handler {
	return &Handler{svc: svc, auth: authSvc, spaces: spacesSvc}
}

// Mount registers the routes on r (the /api/v1 router). Any space member may manage
// accounts. Space routes carry the full path because the spaces handler owns the
// /spaces/{spaceId} mount point.
func (h *Handler) Mount(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(h.auth.Middleware, h.spaces.Middleware)
		const p = "/spaces/{spaceId}/investment-accounts"
		r.Get(p, h.list)
		r.Post(p, h.create)
		r.Get(p+"/{id}", h.get)
		r.Patch(p+"/{id}", h.update)
		r.Delete(p+"/{id}", h.delete)
		r.Get(p+"/{id}/participants", h.participants)
		r.Put(p+"/{id}/participants", h.setParticipants)
		r.Delete(p+"/{id}/participants", h.stopSharing)
		r.Get(p+"/{id}/share-changes", h.shareChanges)
	})

	// Full paths, not r.Route("/me"): the users handler already owns that mount point.
	r.Group(func(r chi.Router) {
		r.Use(h.auth.Middleware)
		r.Get("/me/shared-investment-account-invitations", h.invitations)
		r.Post("/me/shared-investment-account-invitations/{participantId}/accept", h.acceptInvitation)
		r.Post("/me/shared-investment-account-invitations/{participantId}/decline", h.declineInvitation)
		r.Post("/me/shared-investment-accounts/{participantId}/leave", h.leave)
	})
}

// --- DTOs --------------------------------------------------------------------------

// AccountDTO is the public representation of an investment account with its combined valuation.
type AccountDTO struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Kind string    `json:"kind" enums:"SECURITIES,EXCHANGE,FUNDS"`
	// Value, Cost and UnrealizedPL are the viewer's share (the whole account unless it is shared),
	// in the space's base currency.
	Value        money.Amount `json:"value" swaggertype:"string"`
	Cost         money.Amount `json:"cost" swaggertype:"string"`
	UnrealizedPL money.Amount `json:"unrealizedPl" swaggertype:"string"`
	Currency     string       `json:"currency" example:"USD"`
	Holdings     int          `json:"holdings"`
	IsShared     bool         `json:"isShared"`
	ArchivedAt   *time.Time   `json:"archivedAt"`
	CreatedAt    time.Time    `json:"createdAt"`
	// Ownership is OWNER for this space's own accounts and SHARED_IN for ones shared in.
	Ownership  string `json:"ownership" enums:"OWNER,SHARED_IN"`
	MyShareBps int    `json:"myShareBps" example:"10000"`
}

func toDTO(a Account) AccountDTO {
	d := AccountDTO{
		ID: a.ID, Name: a.Name, Kind: a.Kind, Currency: a.Currency, Holdings: a.Holdings, IsShared: a.IsShared,
		Value: money.NewAmount(a.Value, a.Currency), Cost: money.NewAmount(a.Cost, a.Currency),
		UnrealizedPL: money.NewAmount(a.UnrealizedPL, a.Currency), CreatedAt: a.CreatedAt.UTC(),
		Ownership: a.Ownership, MyShareBps: a.MyShareBps,
	}
	if a.ArchivedAt != nil {
		t := a.ArchivedAt.UTC()
		d.ArchivedAt = &t
	}
	return d
}

// ListResponse lists an space's investment accounts.
type ListResponse struct {
	Items []AccountDTO `json:"items"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func accountID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return uuid.Nil, errAccountNF
	}
	return id, nil
}

// --- handlers ------------------------------------------------------------------------

type createRequest struct {
	Name string `json:"name" validate:"required,min=1,max=60"`
	Kind string `json:"kind" validate:"required,oneof=SECURITIES EXCHANGE FUNDS"`
}

// create godoc
//
//	@Summary		Create an investment account
//	@Description	kind is SECURITIES (holds ID_STOCK/US_STOCK), EXCHANGE (CRYPTO) or FUNDS (MUTUAL_FUND/GLOBAL_ETF). Names are unique per space (case-insensitive, 409 ACCOUNT_NAME_TAKEN).
//	@Tags			investment-accounts
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string			true	"Space ID"
//	@Param			body	body		createRequest	true	"Account"
//	@Success		201		{object}	AccountDTO
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		409		{object}	httpx.ErrorEnvelope	"ACCOUNT_NAME_TAKEN"
//	@Router			/spaces/{spaceId}/investment-accounts [post]
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	spaceID := spaces.SpaceIDFromContext(r.Context())
	req, err := httpx.DecodeAndValidate[createRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	acc, err := h.svc.Create(r.Context(), spaceID, user.ID, req.Name, req.Kind)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := h.svc.Get(r.Context(), spaceID, user.ID, acc.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toDTO(out))
}

// list godoc
//
//	@Summary	List investment accounts with their combined valuation
//	@Tags		investment-accounts
//	@Security	BearerAuth
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Success	200		{object}	ListResponse
//	@Failure	404		{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/investment-accounts [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	rows, err := h.svc.List(r.Context(), spaces.SpaceIDFromContext(r.Context()), user.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	items := make([]AccountDTO, 0, len(rows))
	for _, a := range rows {
		items = append(items, toDTO(a))
	}
	writeJSON(w, http.StatusOK, ListResponse{Items: items})
}

// get godoc
//
//	@Summary	Get an investment account with its combined valuation
//	@Tags		investment-accounts
//	@Security	BearerAuth
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Param		id		path		string	true	"Account ID"
//	@Success	200		{object}	AccountDTO
//	@Failure	404		{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/investment-accounts/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	id, err := accountID(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	acc, err := h.svc.Get(r.Context(), spaces.SpaceIDFromContext(r.Context()), user.ID, id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(acc))
}

type updateRequest struct {
	Name     *string `json:"name" validate:"omitempty,min=1,max=60"`
	Archived *bool   `json:"archived"`
}

// update godoc
//
//	@Summary		Rename, archive or unarchive an account
//	@Description	`archived: true` hides it from the active list without requiring it to be empty; `archived: false` brings it back.
//	@Tags			investment-accounts
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string			true	"Space ID"
//	@Param			id		path		string			true	"Account ID"
//	@Param			body	body		updateRequest	true	"Fields to change"
//	@Success		200		{object}	AccountDTO
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		403		{object}	httpx.ErrorEnvelope	"OWNER_ONLY"
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Failure		409		{object}	httpx.ErrorEnvelope	"ACCOUNT_NAME_TAKEN"
//	@Router			/spaces/{spaceId}/investment-accounts/{id} [patch]
func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	spaceID := spaces.SpaceIDFromContext(r.Context())
	user, _ := auth.UserFromContext(r.Context())
	id, err := accountID(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req, err := httpx.DecodeAndValidate[updateRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Name != nil {
		if _, err := h.svc.Rename(r.Context(), spaceID, user.ID, id, *req.Name); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	if req.Archived != nil {
		var err error
		if *req.Archived {
			_, err = h.svc.Archive(r.Context(), spaceID, user.ID, id)
		} else {
			_, err = h.svc.Unarchive(r.Context(), spaceID, user.ID, id)
		}
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	acc, err := h.svc.Get(r.Context(), spaceID, user.ID, id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(acc))
}

// delete godoc
//
//	@Summary		Delete an account
//	@Description	Only when it holds no investments (409 ACCOUNT_NOT_EMPTY — archive it instead, with PATCH {archived:true}).
//	@Tags			investment-accounts
//	@Security		BearerAuth
//	@Param			spaceId	path	string	true	"Space ID"
//	@Param			id		path	string	true	"Account ID"
//	@Success		204
//	@Failure		403	{object}	httpx.ErrorEnvelope	"OWNER_ONLY"
//	@Failure		404	{object}	httpx.ErrorEnvelope
//	@Failure		409	{object}	httpx.ErrorEnvelope	"ACCOUNT_NOT_EMPTY"
//	@Router			/spaces/{spaceId}/investment-accounts/{id} [delete]
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	id, err := accountID(r)
	if err == nil {
		user, _ := auth.UserFromContext(r.Context())
		err = h.svc.Delete(r.Context(), spaces.SpaceIDFromContext(r.Context()), user.ID, id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- sharing -----------------------------------------------------------------------

// ParticipantDTO is a person an account is shared with. Other people's email addresses
// are masked unless the viewer is the owner (GET .../participants).
type ParticipantDTO struct {
	ID          uuid.UUID `json:"id"`
	Role        string    `json:"role" enums:"OWNER,PARTICIPANT"`
	DisplayName string    `json:"displayName"`
	Email       *string   `json:"email"`
	SharePct    string    `json:"sharePct" example:"30.00"`
	ShareBps    int       `json:"shareBps" example:"3000"`
	Status      string    `json:"status" enums:"ACTIVE,INVITED,DECLINED,REMOVED"`
	IsMe        bool      `json:"isMe"`
	InvitedAt   time.Time `json:"invitedAt"`
}

func toParticipantDTOs(ps []ParticipantView) []ParticipantDTO {
	out := make([]ParticipantDTO, 0, len(ps))
	for _, p := range ps {
		out = append(out, ParticipantDTO{
			ID: p.ID, Role: p.Role, DisplayName: p.DisplayName, Email: p.Email, SharePct: bpsPct(p.ShareBps),
			ShareBps: p.ShareBps, Status: p.Status, IsMe: p.IsMe, InvitedAt: p.InvitedAt,
		})
	}
	return out
}

// ParticipantsResponse lists the people an account is shared with.
type ParticipantsResponse struct {
	Items []ParticipantDTO `json:"items"`
}

// participants godoc
//
//	@Summary	List who an account is shared with (owner only)
//	@Tags		investment-account-sharing
//	@Security	BearerAuth
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Param		id		path		string	true	"Account ID"
//	@Success	200		{object}	ParticipantsResponse
//	@Failure	403		{object}	httpx.ErrorEnvelope	"OWNER_ONLY"
//	@Failure	404		{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/investment-accounts/{id}/participants [get]
func (h *Handler) participants(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := accountID(r)
	var ps []ParticipantView
	if err == nil {
		ps, err = h.svc.Participants(r.Context(), spaces.SpaceIDFromContext(r.Context()), id, user)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ParticipantsResponse{Items: toParticipantDTOs(ps)})
}

type participantRequest struct {
	ParticipantID *uuid.UUID `json:"participantId"`
	Email         *string    `json:"email" validate:"omitempty,max=254"`
	DisplayName   string     `json:"displayName" validate:"required,min=1,max=120"`
	SharePct      string     `json:"sharePct" validate:"required,max=16" example:"30.00"`
	IsOwner       bool       `json:"isOwner"`
}

// SetParticipantsRequest is the full replacement list of participants.
type SetParticipantsRequest struct {
	Participants []participantRequest `json:"participants" validate:"required,min=1,max=50,dive"`
}

// SetParticipantsResponse is the new participant list plus the account as it is now, so the
// client can update in place (isShared, participants) without refetching.
type SetParticipantsResponse struct {
	Items   []ParticipantDTO `json:"items"`
	Account AccountDTO       `json:"account"`
}

// setParticipants godoc
//
//	@Summary		Share an account: replace the participant list (owner only)
//	@Description	Full replacement. Include yourself (`isOwner: true`, or your own email) with a share above 0. Shares are percentages with up to 2 decimals and the shares of all participants must add up to exactly 100.00 (422 SHARE_TOTAL_INVALID); at most 10 people (422 PARTICIPANT_LIMIT). A participant with an `email` becomes INVITED, one with only a `displayName` is ACTIVE right away. Every holding currently grouped under the account (and any added later) inherits these shares. Only the owner may edit the participant list (403 OWNER_ONLY for other members of the space).
//	@Tags			investment-account-sharing
//	@Security		BearerAuth
//	@Accept			json
//	@Produce		json
//	@Param			spaceId	path		string					true	"Space ID"
//	@Param			id		path		string					true	"Account ID"
//	@Param			body	body		SetParticipantsRequest	true	"Participants"
//	@Success		200		{object}	SetParticipantsResponse
//	@Failure		400		{object}	httpx.ErrorEnvelope
//	@Failure		403		{object}	httpx.ErrorEnvelope	"OWNER_ONLY"
//	@Failure		404		{object}	httpx.ErrorEnvelope
//	@Failure		422		{object}	httpx.ErrorEnvelope	"SHARE_TOTAL_INVALID / PARTICIPANT_LIMIT"
//	@Router			/spaces/{spaceId}/investment-accounts/{id}/participants [put]
func (h *Handler) setParticipants(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := accountID(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req, err := httpx.DecodeAndValidate[SetParticipantsRequest](r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in := make([]ParticipantInput, 0, len(req.Participants))
	for i, p := range req.Participants {
		pct, perr := decimal.NewFromString(strings.TrimSpace(p.SharePct))
		if perr != nil {
			httpx.WriteError(w, r, apperror.Validation("Validation failed", map[string]any{
				"participants[" + strconv.Itoa(i) + "].sharePct": "must be a number like 30.00"}))
			return
		}
		pi := ParticipantInput{ParticipantID: p.ParticipantID, DisplayName: p.DisplayName, SharePct: pct, IsOwner: p.IsOwner}
		if p.Email != nil {
			pi.Email = strings.ToLower(strings.TrimSpace(*p.Email))
		}
		in = append(in, pi)
	}
	spaceID := spaces.SpaceIDFromContext(r.Context())
	ps, err := h.svc.SetParticipants(r.Context(), spaceID, id, user, in)
	var acc Account
	if err == nil {
		acc, err = h.svc.Get(r.Context(), spaceID, user.ID, id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, SetParticipantsResponse{Items: toParticipantDTOs(ps), Account: toDTO(acc)})
}

// stopSharing godoc
//
//	@Summary		Stop sharing: 100% returns to the owner and everyone else is removed (owner only)
//	@Description	Answers 204. With `?return=account` it answers 200 with the account as it is now, so the client can update in place.
//	@Tags			investment-account-sharing
//	@Security		BearerAuth
//	@Produce		json
//	@Param			spaceId	path	string	true	"Space ID"
//	@Param			id		path	string	true	"Account ID"
//	@Param			return	query	string	false	"account: answer 200 with the account instead of 204"
//	@Success		204
//	@Success		200	{object}	AccountDTO
//	@Failure	403	{object}	httpx.ErrorEnvelope	"OWNER_ONLY"
//	@Failure	404	{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/investment-accounts/{id}/participants [delete]
func (h *Handler) stopSharing(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	spaceID := spaces.SpaceIDFromContext(r.Context())
	id, err := accountID(r)
	ret := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("return")))
	if err == nil && ret != "" && ret != "account" {
		err = apperror.Validation("Validation failed", map[string]any{"return": "must be: account"})
	}
	if err == nil {
		err = h.svc.StopSharing(r.Context(), spaceID, id, user)
	}
	var acc Account
	if err == nil && ret == "account" {
		acc, err = h.svc.Get(r.Context(), spaceID, user.ID, id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if ret == "account" {
		writeJSON(w, http.StatusOK, toDTO(acc))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ShareChangeDTO is one entry of the audit trail.
type ShareChangeDTO struct {
	ID        uuid.UUID       `json:"id"`
	ChangedBy uuid.UUID       `json:"changedById"`
	Before    json.RawMessage `json:"before" swaggertype:"object"`
	After     json.RawMessage `json:"after" swaggertype:"object"`
	CreatedAt time.Time       `json:"createdAt"`
}

// shareChanges godoc
//
//	@Summary	Audit trail of an account's sharing arrangement, newest first (owner only)
//	@Tags		investment-account-sharing
//	@Security	BearerAuth
//	@Produce	json
//	@Param		spaceId	path		string	true	"Space ID"
//	@Param		id		path		string	true	"Account ID"
//	@Success	200		{array}		ShareChangeDTO
//	@Failure	403		{object}	httpx.ErrorEnvelope	"OWNER_ONLY"
//	@Failure	404		{object}	httpx.ErrorEnvelope
//	@Router		/spaces/{spaceId}/investment-accounts/{id}/share-changes [get]
func (h *Handler) shareChanges(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := accountID(r)
	var rows []sqlc.InvestmentAccountShareChange
	if err == nil {
		rows, err = h.svc.ShareChanges(r.Context(), spaces.SpaceIDFromContext(r.Context()), id, user.ID)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := make([]ShareChangeDTO, 0, len(rows))
	for _, c := range rows {
		out = append(out, ShareChangeDTO{ID: c.ID, ChangedBy: c.ChangedByID, Before: c.Before, After: c.After, CreatedAt: c.CreatedAt.UTC()})
	}
	writeJSON(w, http.StatusOK, out)
}

// InvitationDTO is a pending invitation to co-own an account.
type InvitationDTO struct {
	ParticipantID uuid.UUID `json:"participantId"`
	OwnerName     string    `json:"ownerName"`
	Account       struct {
		Name string `json:"name"`
		Kind string `json:"kind" enums:"SECURITIES,EXCHANGE,FUNDS"`
	} `json:"account"`
	SharePct  string    `json:"sharePct" example:"30.00"`
	ShareBps  int       `json:"shareBps"`
	InvitedAt time.Time `json:"invitedAt"`
}

// invitations godoc
//
//	@Summary		My pending shared-account invitations
//	@Description	Invitations addressed to my account or to my account's email (case-insensitive), including ones sent before I registered.
//	@Tags			investment-account-sharing
//	@Security		BearerAuth
//	@Produce		json
//	@Success		200	{array}	InvitationDTO
//	@Router			/me/shared-investment-account-invitations [get]
func (h *Handler) invitations(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	inv, err := h.svc.Invitations(r.Context(), user)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := make([]InvitationDTO, 0, len(inv))
	for _, i := range inv {
		d := InvitationDTO{ParticipantID: i.ParticipantID, OwnerName: i.OwnerName, SharePct: bpsPct(i.ShareBps), ShareBps: i.ShareBps, InvitedAt: i.InvitedAt}
		d.Account.Name, d.Account.Kind = i.Name, i.Kind
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, out)
}

type acceptRequest struct {
	SpaceID uuid.UUID `json:"spaceId" validate:"required" swaggertype:"string"`
}

// AcceptResponse says where the accepted account can be opened.
type AcceptResponse struct {
	SpaceID   uuid.UUID `json:"spaceId"`
	AccountID uuid.UUID `json:"accountId"`
}

func participantID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "participantId"))
	if err != nil {
		return uuid.Nil, errInvitationNF
	}
	return id, nil
}

// acceptInvitation godoc
//
//	@Summary		Accept a shared-account invitation
//	@Description	The account is attached to the given space (you must be a member of it, and it must not be the owner's space); every holding currently grouped under it (and any added later) counts your share.
//	@Tags			investment-account-sharing
//	@Security		BearerAuth
//	@Accept			json
//	@Param			participantId	path		string			true	"Invitation (participant) ID"
//	@Produce		json
//	@Param			body			body		acceptRequest	true	"Space to attach it to"
//	@Success		200				{object}	AcceptResponse
//	@Failure		400	{object}	httpx.ErrorEnvelope
//	@Failure		404	{object}	httpx.ErrorEnvelope
//	@Failure		409	{object}	httpx.ErrorEnvelope	"SHARE_INVITATION_ANSWERED"
//	@Router			/me/shared-investment-account-invitations/{participantId}/accept [post]
func (h *Handler) acceptInvitation(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := participantID(r)
	var req acceptRequest
	if err == nil {
		req, err = httpx.DecodeAndValidate[acceptRequest](r)
	}
	var accID uuid.UUID
	if err == nil {
		accID, err = h.svc.AcceptInvitation(r.Context(), user, id, req.SpaceID)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, AcceptResponse{SpaceID: req.SpaceID, AccountID: accID})
}

// declineInvitation godoc
//
//	@Summary	Decline a shared-account invitation (the share stays allocated until the owner changes it)
//	@Tags		investment-account-sharing
//	@Security	BearerAuth
//	@Param		participantId	path	string	true	"Invitation (participant) ID"
//	@Success	204
//	@Failure	404	{object}	httpx.ErrorEnvelope
//	@Failure	409	{object}	httpx.ErrorEnvelope	"SHARE_INVITATION_ANSWERED"
//	@Router		/me/shared-investment-account-invitations/{participantId}/decline [post]
func (h *Handler) declineInvitation(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := participantID(r)
	if err == nil {
		err = h.svc.DeclineInvitation(r.Context(), user, id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// leave godoc
//
//	@Summary		Leave a shared account
//	@Description	My share stays allocated but becomes a name-only participant; the owner finds the change in the audit trail.
//	@Tags			investment-account-sharing
//	@Security		BearerAuth
//	@Param			participantId	path	string	true	"My participant ID"
//	@Success		204
//	@Failure		404	{object}	httpx.ErrorEnvelope
//	@Failure		422	{object}	httpx.ErrorEnvelope	"SHARE_OWNER_CANNOT_LEAVE"
//	@Router			/me/shared-investment-accounts/{participantId}/leave [post]
func (h *Handler) leave(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	id, err := participantID(r)
	if err == nil {
		err = h.svc.LeaveSharedAccount(r.Context(), user, id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
