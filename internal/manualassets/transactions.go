package manualassets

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
)

// Transaction kinds of a fixed asset.
const (
	TxBuy  = "BUY"
	TxSell = "SELL"
)

// ReasonTransaction is the value change written by a purchase or sale.
const ReasonTransaction = "TRANSACTION"

// Error codes of the fixed asset transactions.
const (
	CodeTxNotSupported   = "ASSET_TRANSACTION_NOT_SUPPORTED"
	CodeTxNotFound       = "ASSET_TRANSACTION_NOT_FOUND"
	CodeSellExceedsValue = "SELL_EXCEEDS_VALUE"
	CodeUseTxDelete      = "USE_TRANSACTION_DELETE"
)

var errTxNF = apperror.New(404, CodeTxNotFound, "Transaction not found")

// TxInput is a purchase or sale of a fixed asset. Amount is what was paid (BUY) or received (SELL); ValueSold is the part of
// the asset's current value that left, SELL only.
type TxInput struct {
	Kind       string
	OccurredOn time.Time
	Amount     decimal.Decimal
	ValueSold  *decimal.Decimal
	Note       *string
}

// computeSell is the sale of valueSold out of an asset worth value and costing cost: the cost leaves in proportion (all of
// it for a full sale) and the gain is what was received minus that cost.
func computeSell(cost, value, valueSold, proceeds decimal.Decimal) (costRemoved, gain decimal.Decimal, err error) {
	if !value.IsPositive() || valueSold.GreaterThan(value) {
		return costRemoved, gain, apperror.Unprocessable(CodeSellExceedsValue, "The value sold is more than the asset is worth ("+value.String()+")")
	}
	if valueSold.Equal(value) {
		costRemoved = cost
	} else {
		costRemoved = cost.Mul(valueSold).Div(value).Round(8)
	}
	return costRemoved, proceeds.Sub(costRemoved), nil
}

// AddTransaction records a purchase (cost and value go up by the amount) or a sale (value and a proportional share of the cost
// go out) of a fixed asset. No wallet moves. It writes a TRANSACTION entry in the value history so the history stays whole.
func (s *Service) AddTransaction(ctx context.Context, spaceID, userID, id uuid.UUID, in TxInput) (sqlc.ManualAssetTransaction, Asset, error) {
	var t sqlc.ManualAssetTransaction
	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		a, err := q.GetManualAssetForUpdate(ctx, sqlc.GetManualAssetForUpdateParams{ID: id, SpaceID: spaceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errAssetNF
		}
		if err != nil {
			return err
		}
		if a.Kind != KindFixedAsset {
			return apperror.Unprocessable(CodeTxNotSupported, "Only fixed assets can be bought and sold")
		}
		value, cost := a.CurrentValue, a.CostBasis
		p := sqlc.InsertAssetTransactionParams{AssetID: id, Kind: in.Kind, OccurredOn: in.OccurredOn, Amount: in.Amount, Note: in.Note, CreatedByID: userID}
		switch in.Kind {
		case TxBuy:
			value, cost = value.Add(in.Amount), cost.Add(in.Amount)
		case TxSell:
			if in.ValueSold == nil {
				return apperror.Validation("Validation failed", map[string]any{"valueSold": "is required for a sale"})
			}
			removed, gain, err := computeSell(cost, value, *in.ValueSold, in.Amount)
			if err != nil {
				return err
			}
			value, cost = value.Sub(*in.ValueSold), cost.Sub(removed)
			p.ValueSold = decimal.NullDecimal{Decimal: *in.ValueSold, Valid: true}
			p.CostRemoved = decimal.NullDecimal{Decimal: removed, Valid: true}
			p.RealizedGain = decimal.NullDecimal{Decimal: gain, Valid: true}
		default:
			return apperror.Validation("Validation failed", map[string]any{"kind": "must be BUY or SELL"})
		}
		if t, err = q.InsertAssetTransaction(ctx, p); err != nil {
			return err
		}
		if err := q.SetManualAssetValueAndCost(ctx, sqlc.SetManualAssetValueAndCostParams{ID: id, CurrentValue: value, CostBasis: cost}); err != nil {
			return err
		}
		return q.InsertValueChange(ctx, sqlc.InsertValueChangeParams{
			AssetID: id, PreviousValue: a.CurrentValue, NewValue: value, Reason: ReasonTransaction,
			AssetTransactionID: uuid.NullUUID{UUID: t.ID, Valid: true},
		})
	})
	if err != nil {
		return t, Asset{}, err
	}
	a, err := s.Get(ctx, spaceID, id)
	return t, a, err
}

// TxList is the purchases and sales of a fixed asset, newest first.
type TxList struct {
	Items []sqlc.ManualAssetTransaction
	// DeletableID is the transaction that can be deleted now: the one behind the newest value change, if any.
	DeletableID uuid.NullUUID
}

// Transactions lists the purchases and sales of a fixed asset.
func (s *Service) Transactions(ctx context.Context, spaceID, id uuid.UUID) (TxList, error) {
	a, err := s.q.GetManualAsset(ctx, sqlc.GetManualAssetParams{ID: id, SpaceID: spaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return TxList{}, errAssetNF
	}
	if err != nil {
		return TxList{}, err
	}
	if a.Kind != KindFixedAsset {
		return TxList{}, apperror.Unprocessable(CodeTxNotSupported, "Only fixed assets can be bought and sold")
	}
	items, err := s.q.ListAssetTransactions(ctx, id)
	if err != nil {
		return TxList{}, err
	}
	out := TxList{Items: items}
	if newest, err := s.q.NewestValueChange(ctx, id); err == nil {
		out.DeletableID = newest.AssetTransactionID
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return TxList{}, err
	}
	return out, nil
}

// DeleteTransaction undoes a purchase or sale: value and cost go back as they were and its value-history entry goes too. Only
// the newest change of the asset can be undone (a later change stores its own previous value), else 409 VALUE_CHANGED_SINCE.
func (s *Service) DeleteTransaction(ctx context.Context, spaceID, assetID, txID uuid.UUID) (Asset, error) {
	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		a, err := q.GetManualAssetForUpdate(ctx, sqlc.GetManualAssetForUpdateParams{ID: assetID, SpaceID: spaceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errAssetNF
		}
		if err != nil {
			return err
		}
		t, err := q.GetAssetTransaction(ctx, sqlc.GetAssetTransactionParams{ID: txID, AssetID: assetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errTxNF
		}
		if err != nil {
			return err
		}
		newest, err := q.NewestValueChange(ctx, assetID)
		if err != nil {
			return err
		}
		if !newest.AssetTransactionID.Valid || newest.AssetTransactionID.UUID != t.ID {
			return apperror.Conflict(CodeValueChangedSince, "The value changed again after this transaction; undo the newer entries first")
		}
		value, cost := a.CurrentValue, a.CostBasis
		if t.Kind == TxBuy {
			value, cost = value.Sub(t.Amount), cost.Sub(t.Amount)
		} else {
			value, cost = value.Add(t.ValueSold.Decimal), cost.Add(t.CostRemoved.Decimal)
		}
		if err := q.SetManualAssetValueAndCost(ctx, sqlc.SetManualAssetValueAndCostParams{ID: assetID, CurrentValue: value, CostBasis: cost}); err != nil {
			return err
		}
		if err := q.DeleteValueChangeOfAssetTransaction(ctx, sqlc.DeleteValueChangeOfAssetTransactionParams{AssetTransactionID: uuid.NullUUID{UUID: t.ID, Valid: true}, AssetID: assetID}); err != nil {
			return err
		}
		return q.DeleteAssetTransaction(ctx, sqlc.DeleteAssetTransactionParams{ID: t.ID, AssetID: assetID})
	})
	if err != nil {
		return Asset{}, err
	}
	return s.Get(ctx, spaceID, assetID)
}
