//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/JonathanRainee/hzzt/internal/marketdata/marketstack"
)

func idInv(sym string, extra ...any) map[string]any {
	return clone(bbca, append([]any{"name", sym, "symbol", sym, "priceMode", "AUTO"}, extra...)...)
}

func TestIDStockSearch(t *testing.T) {
	s := NewTestServer(t)
	u := s.register("jane@example.com")

	got := s.searchStocks(u, "?q=bbca&kind=ID")
	assert.Equal(t, []string{"BBCA"}, coinSymbols(got), "an exact ticker is looked up and cached")
	assert.Equal(t, 1, s.Marketstack.Calls)
	assert.Equal(t, 1, s.localInstruments("MARKETSTACK"))

	s.searchStocks(u, "?q=bbca&kind=ID")
	assert.Equal(t, 1, s.Marketstack.Calls, "a cached ticker is served locally")

	assert.Empty(t, s.searchStocks(u, "?q=zzzz&kind=ID"), "an unknown ticker finds nothing")
	assert.Equal(t, http.StatusBadRequest, s.Get("/api/v1/market/stocks/search?q=a&kind=BOND", bearer(u.AccessToken)).Status)

	s.Marketstack.Err = marketstack.ErrRateLimited
	assert.Empty(t, s.searchStocks(u, "?q=tlkm&kind=ID"), "a failing provider never fails the search")
}

func TestIDStockInvestmentsGetTheLastClose(t *testing.T) {
	ctx := context.Background()
	s := NewTestServer(t)
	e := newInvEnv(s)
	s.Clock.Set(time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC))

	t.Run("AUTO links the ticker and prices it in IDR", func(t *testing.T) {
		inv := e.must(idInv("bbca"))
		require.NotNil(t, inv.InstrumentID)
		v := inv.Valuation
		assert.Equal(t, "MARKET", v.PriceSource)
		assert.True(t, dec("5950").Equal(dec(v.Price)), v.Price)
		assert.True(t, dec("1190000").Equal(dec(v.MarketValue)), "2 lots = 200 shares × 5950")
		require.NotNil(t, v.PriceAsOf)
		assert.Equal(t, "2026-01-15T09:00:00Z", *v.PriceAsOf, "the session's close, 16:00 WIB")
		var cur string
		require.NoError(t, s.Tx.QueryRow(ctx, `SELECT currency FROM market_prices`).Scan(&cur))
		assert.Equal(t, "IDR", cur)
	})

	t.Run("an unknown ticker cannot be linked", func(t *testing.T) {
		res := s.Do(http.MethodPost, "/api/v1/spaces/"+e.sid+"/investments", idInv("nope"), bearer(e.u.AccessToken))
		assert.Equal(t, http.StatusUnprocessableEntity, res.Status, res.Body)
	})

	t.Run("the scheduled job refreshes every holding in one call", func(t *testing.T) {
		e.must(idInv("tlkm"))
		s.Marketstack.Calls = 0
		s.Marketstack.Closes["BBCA"], s.Marketstack.Closes["TLKM"] = "6000", "2100"
		s.Marketstack.Day = time.Date(2026, 1, 16, 0, 0, 0, 0, time.UTC)
		res, err := s.Market.RefreshIDStockPrices(ctx)
		require.NoError(t, err)
		require.Equal(t, "SUCCESS", res.Status, "%v", res.Err)
		assert.Equal(t, 2, res.Items)
		assert.Equal(t, 1, s.Marketstack.Calls)
		var p string
		require.NoError(t, s.Tx.QueryRow(ctx, `SELECT p.price::float8::text FROM market_prices p JOIN market_instruments i ON i.id = p.instrument_id WHERE i.symbol = 'BBCA'`).Scan(&p))
		assert.Equal(t, "6000", p)
	})

	t.Run("the price can be typed by hand and put back on the market", func(t *testing.T) {
		inv := e.must(idInv("goto"))
		assert.Equal(t, "MARKET", inv.Valuation.PriceSource)
		up := e.patch(inv.ID, map[string]any{"priceMode": "MANUAL", "manualPrice": "123", "manualCurrentValue": nil})
		require.Equal(t, http.StatusOK, up.Status, string(up.Body))
		got := e.get(inv.ID)
		assert.Equal(t, "MANUAL", got.PriceMode)
		assert.Equal(t, "MANUAL", got.Valuation.PriceSource)
		assert.True(t, dec("123").Equal(dec(got.Valuation.Price)))
		back := e.patch(inv.ID, map[string]any{"priceMode": "AUTO"})
		require.Equal(t, http.StatusOK, back.Status, string(back.Body))
		assert.Equal(t, "MARKET", e.get(inv.ID).Valuation.PriceSource)
	})
}
