//go:build e2e

package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type assetWithTxBody struct {
	ID             string  `json:"id"`
	CurrentValue   string  `json:"currentValue"`
	CostBasis      *string `json:"costBasis"`
	UnrealizedGain *string `json:"unrealizedGain"`
	RealizedGain   *string `json:"realizedGain"`
	History        []struct {
		ID                 string  `json:"id"`
		CanRevert          bool    `json:"canRevert"`
		Reason             string  `json:"reason"`
		PreviousValue      string  `json:"previousValue"`
		NewValue           string  `json:"newValue"`
		AssetTransactionID *string `json:"assetTransactionId"`
	} `json:"history"`
}

type assetTxBody struct {
	ID           string  `json:"id"`
	Kind         string  `json:"kind"`
	OccurredOn   string  `json:"occurredOn"`
	Amount       string  `json:"amount"`
	ValueSold    *string `json:"valueSold"`
	CostRemoved  *string `json:"costRemoved"`
	RealizedGain *string `json:"realizedGain"`
	CanDelete    bool    `json:"canDelete"`
}

type assetTxListBody struct {
	Currency string   `json:"currency"`
	Items    []assetTxBody `json:"items"`
}

func assetTxURL(sid, asset string, rest ...string) string {
	return assetURL(sid, "/", asset, "/transactions") + strings.Join(rest, "")
}

func (e *assetEnv) getTxAsset(id string) assetWithTxBody {
	e.s.t.Helper()
	res := e.s.Get(assetURL(e.sid, "/", id), bearer(e.u.AccessToken))
	require.Equal(e.s.t, http.StatusOK, res.Status, string(res.Body))
	var a assetWithTxBody
	res.JSON(e.s.t, &a)
	return a
}

func (e *assetEnv) tx(asset string, body map[string]any) Response {
	return e.s.Do(http.MethodPost, assetTxURL(e.sid, asset), body, bearer(e.u.AccessToken))
}

func (e *assetEnv) mustTx(asset string, body map[string]any) assetTxBody {
	e.s.t.Helper()
	res := e.tx(asset, body)
	require.Equal(e.s.t, http.StatusCreated, res.Status, string(res.Body))
	var r struct {
		Transaction assetTxBody `json:"transaction"`
	}
	res.JSON(e.s.t, &r)
	return r.Transaction
}

func (e *assetEnv) txList(asset string) assetTxListBody {
	e.s.t.Helper()
	res := e.s.Get(assetTxURL(e.sid, asset), bearer(e.u.AccessToken))
	require.Equal(e.s.t, http.StatusOK, res.Status, string(res.Body))
	var l assetTxListBody
	res.JSON(e.s.t, &l)
	return l
}

func (e *assetEnv) delTx(asset, id string) Response {
	return e.s.Do(http.MethodDelete, assetTxURL(e.sid, asset, "/", id), nil, bearer(e.u.AccessToken))
}

func same(t *testing.T, want string, got *string, msg string) {
	t.Helper()
	require.NotNil(t, got, msg)
	assert.True(t, dec(want).Equal(dec(*got)), "%s: want %s got %s", msg, want, *got)
}

func TestFixedAssetPurchasesAndSales(t *testing.T) {
	s := NewTestServer(t)
	e := newAssetEnv(t, s)
	house := e.must(map[string]any{"kind": "FIXED_ASSET", "name": "House", "currentValue": "1000"})

	t.Run("a new fixed asset costs what it is worth; other kinds have no cost basis", func(t *testing.T) {
		a := e.getTxAsset(house.ID)
		same(t, "1000", a.CostBasis, "cost")
		same(t, "0", a.UnrealizedGain, "unrealised")
		same(t, "0", a.RealizedGain, "realised")
		loan := e.must(map[string]any{"kind": "LIABILITY", "name": "Loan", "currentValue": "50"})
		assert.Nil(t, e.getTxAsset(loan.ID).CostBasis)
	})

	t.Run("a purchase raises cost and value, and moves no wallet", func(t *testing.T) {
		cashBefore := dec(s.networth(e.u, e.sid).Cash)
		tx := e.mustTx(house.ID, map[string]any{"kind": "BUY", "occurredOn": "2026-11-01", "amount": "500", "note": "extension"})
		assert.Equal(t, "BUY", tx.Kind)
		assert.Equal(t, "2026-11-01", tx.OccurredOn)
		assert.Nil(t, tx.ValueSold)
		a := e.getTxAsset(house.ID)
		assert.True(t, dec("1500").Equal(dec(a.CurrentValue)))
		same(t, "1500", a.CostBasis, "cost")
		same(t, "0", a.UnrealizedGain, "unrealised")
		assert.True(t, cashBefore.Equal(dec(s.networth(e.u, e.sid).Cash)), "wallets untouched")
		require.Len(t, a.History, 2)
		assert.Equal(t, "TRANSACTION", a.History[0].Reason)
		assert.False(t, a.History[0].CanRevert, "a transaction entry is undone by deleting the transaction")
		require.NotNil(t, a.History[0].AssetTransactionID)
		assert.Equal(t, tx.ID, *a.History[0].AssetTransactionID)
	})

	t.Run("a revaluation moves the value, not the cost; deleting an older transaction is then 409", func(t *testing.T) {
		require.Equal(t, http.StatusOK, e.patch(house.ID, map[string]any{"currentValue": "2000"}).Status)
		a := e.getTxAsset(house.ID)
		same(t, "1500", a.CostBasis, "cost")
		same(t, "500", a.UnrealizedGain, "unrealised")
		l := e.txList(house.ID)
		require.Len(t, l.Items, 1)
		assert.False(t, l.Items[0].CanDelete, "a newer value change exists")
		res := e.delTx(house.ID, l.Items[0].ID)
		require.Equal(t, http.StatusConflict, res.Status, string(res.Body))
		assert.Equal(t, "VALUE_CHANGED_SINCE", errCode(t, res))
	})

	t.Run("a partial sale removes value and a proportional cost, and books the gain", func(t *testing.T) {
		tx := e.mustTx(house.ID, map[string]any{"kind": "SELL", "occurredOn": "2026-11-20", "amount": "1200", "valueSold": "1000"})
		same(t, "1000", tx.ValueSold, "value sold")
		same(t, "750", tx.CostRemoved, "cost removed: 1500 x 1000 / 2000")
		same(t, "450", tx.RealizedGain, "gain")
		a := e.getTxAsset(house.ID)
		assert.True(t, dec("1000").Equal(dec(a.CurrentValue)))
		same(t, "750", a.CostBasis, "cost")
		same(t, "250", a.UnrealizedGain, "unrealised")
		same(t, "450", a.RealizedGain, "realised")
	})

	t.Run("a full sale at a loss zeroes the asset", func(t *testing.T) {
		tx := e.mustTx(house.ID, map[string]any{"kind": "SELL", "occurredOn": "2026-11-21", "amount": "700", "valueSold": "1000"})
		same(t, "750", tx.CostRemoved, "all the remaining cost")
		same(t, "-50", tx.RealizedGain, "loss")
		a := e.getTxAsset(house.ID)
		assert.True(t, dec("0").Equal(dec(a.CurrentValue)))
		same(t, "0", a.CostBasis, "cost")
		same(t, "400", a.RealizedGain, "realised so far")
		assert.True(t, dec("0").Equal(dec(e.get(house.ID).CurrentValue)))
	})

	t.Run("deleting the newest transaction restores value, cost and realised gain", func(t *testing.T) {
		l := e.txList(house.ID)
		require.Len(t, l.Items, 3)
		assert.Equal(t, "SELL", l.Items[0].Kind)
		assert.True(t, l.Items[0].CanDelete)
		assert.False(t, l.Items[1].CanDelete)
		res := e.delTx(house.ID, l.Items[0].ID)
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		a := e.getTxAsset(house.ID)
		assert.True(t, dec("1000").Equal(dec(a.CurrentValue)))
		same(t, "750", a.CostBasis, "cost")
		same(t, "450", a.RealizedGain, "realised")
		assert.Len(t, a.History, 4, "its history entry went with it")
		assert.Equal(t, http.StatusNotFound, e.delTx(house.ID, l.Items[0].ID).Status)
	})

	t.Run("reverting a TRANSACTION entry points at the transaction", func(t *testing.T) {
		a := e.getTxAsset(house.ID)
		res := e.revert(house.ID, a.History[0].ID)
		require.Equal(t, http.StatusConflict, res.Status, string(res.Body))
		assert.Equal(t, "USE_TRANSACTION_DELETE", errCode(t, res))
	})
}

func TestFixedAssetTransactionRules(t *testing.T) {
	s := NewTestServer(t)
	e := newAssetEnv(t, s)
	house := e.must(map[string]any{"kind": "FIXED_ASSET", "name": "House", "currentValue": "1000"})

	t.Run("a sale cannot be bigger than the value", func(t *testing.T) {
		res := e.tx(house.ID, map[string]any{"kind": "SELL", "occurredOn": "2026-11-20", "amount": "1", "valueSold": "1000.01"})
		require.Equal(t, http.StatusUnprocessableEntity, res.Status, string(res.Body))
		assert.Equal(t, "SELL_EXCEEDS_VALUE", errCode(t, res))
		assert.Empty(t, e.txList(house.ID).Items)
	})

	t.Run("only fixed assets", func(t *testing.T) {
		loan := e.must(map[string]any{"kind": "LIABILITY", "name": "Loan", "currentValue": "50"})
		res := e.tx(loan.ID, map[string]any{"kind": "BUY", "occurredOn": "2026-11-20", "amount": "5"})
		require.Equal(t, http.StatusUnprocessableEntity, res.Status, string(res.Body))
		assert.Equal(t, "ASSET_TRANSACTION_NOT_SUPPORTED", errCode(t, res))
		assert.Equal(t, http.StatusUnprocessableEntity, s.Get(assetTxURL(e.sid, loan.ID), bearer(e.u.AccessToken)).Status)
	})

	t.Run("validation", func(t *testing.T) {
		for name, body := range map[string]map[string]any{
			"no kind":           {"occurredOn": "2026-11-20", "amount": "5"},
			"bad kind":          {"kind": "GIFT", "occurredOn": "2026-11-20", "amount": "5"},
			"no date":           {"kind": "BUY", "amount": "5"},
			"bad date":          {"kind": "BUY", "occurredOn": "20/11/2026", "amount": "5"},
			"future date":       {"kind": "BUY", "occurredOn": "2099-01-01", "amount": "5"},
			"no amount":         {"kind": "BUY", "occurredOn": "2026-11-20"},
			"zero buy":          {"kind": "BUY", "occurredOn": "2026-11-20", "amount": "0"},
			"negative amount":   {"kind": "BUY", "occurredOn": "2026-11-20", "amount": "-5"},
			"buy with sold":     {"kind": "BUY", "occurredOn": "2026-11-20", "amount": "5", "valueSold": "1"},
			"sell without sold": {"kind": "SELL", "occurredOn": "2026-11-20", "amount": "5"},
			"zero sold":         {"kind": "SELL", "occurredOn": "2026-11-20", "amount": "5", "valueSold": "0"},
			"long note":         {"kind": "BUY", "occurredOn": "2026-11-20", "amount": "5", "note": strings.Repeat("n", 1001)},
			"unknown field":     {"kind": "BUY", "occurredOn": "2026-11-20", "amount": "5", "walletId": "x"},
		} {
			res := e.tx(house.ID, body)
			assert.Equal(t, http.StatusBadRequest, res.Status, "%s: %s", name, res.Body)
		}
		assert.Empty(t, e.txList(house.ID).Items, "nothing was stored")
		assert.True(t, dec("1000").Equal(dec(e.get(house.ID).CurrentValue)))
	})

	t.Run("a sale for nothing (a gift) is allowed", func(t *testing.T) {
		tx := e.mustTx(house.ID, map[string]any{"kind": "SELL", "occurredOn": "2026-11-20", "amount": "0", "valueSold": "100"})
		same(t, "-100", tx.RealizedGain, "gain")
	})

	t.Run("auth and spaces", func(t *testing.T) {
		assert.Equal(t, http.StatusUnauthorized, s.Do(http.MethodPost, assetTxURL(e.sid, house.ID), map[string]any{"kind": "BUY"}).Status)
		outsider := s.register("mallory@example.com")
		expectCrossSpace404(t, s, outsider, http.MethodGet, assetTxURL(e.sid, house.ID), nil)
		expectCrossSpace404(t, s, outsider, http.MethodPost, assetTxURL(e.sid, house.ID), map[string]any{"kind": "BUY", "occurredOn": "2026-11-20", "amount": "5"})
	})
}

// A purchase or sale of a fixed asset is money put in or taken out, not market change: the net-worth history counts the
// value that came or went as the contribution of the fixed assets line.
func TestFixedAssetTransactionsAreContributions(t *testing.T) {
	s := NewTestServer(t)
	now := time.Now().UTC()
	e := newAssetEnv(t, s)
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	s.seedFullSnapshot(e.sid, yesterday, "1500", "0", "0", "0", "0")
	s.Clock.Set(now.Add(time.Hour))

	house := e.must(map[string]any{"kind": "FIXED_ASSET", "name": "House", "currentValue": "1000"}) // +1000
	e.mustTx(house.ID, map[string]any{"kind": "BUY", "occurredOn": now.Format("2006-01-02"), "amount": "500"})
	e.mustTx(house.ID, map[string]any{"kind": "SELL", "occurredOn": now.Format("2006-01-02"), "amount": "900", "valueSold": "300"})
	require.Equal(t, http.StatusOK, e.patch(house.ID, map[string]any{"currentValue": "1500"}).Status) // 1200 -> 1500: market

	g := s.growth(e.u, e.sid, "?range=1W")
	assert.True(t, dec("1200").Equal(dec(g.Series.FixedAssets.NetContributions)), "1000 + 500 - 300: %s", g.Series.FixedAssets.NetContributions)
	assert.True(t, dec("300").Equal(dec(g.Series.FixedAssets.MarketChange)), "only the revaluation: %s", g.Series.FixedAssets.MarketChange)
}
