package investments

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wrapped(assetType, quote, qty, price string, accountID *uuid.UUID, updated time.Time) Item {
	i := inv(assetType, quote, qty, "0", price, "0")
	if accountID != nil {
		i.AccountID = uuid.NullUUID{UUID: *accountID, Valid: true}
	}
	i.UpdatedAt = updated
	return Item{Investment: i, Valuation: Value(i, nil, ctx("USD", true, usdIDR, nil), now)}
}

func TestGroupByAccount(t *testing.T) {
	binance, ledger, robinhood := uuid.New(), uuid.New(), uuid.New()
	names := map[uuid.UUID]string{binance: "Binance", ledger: "Ledger Nano", robinhood: "Robinhood"}
	t0 := now
	items := []Item{
		wrapped(TypeCrypto, "USD", "1", "300", &binance, t0),
		wrapped(TypeCrypto, "USD", "1", "100", &binance, t0.Add(time.Hour)),
		wrapped(TypeCrypto, "USD", "1", "100", &ledger, t0),
		wrapped(TypeCrypto, "USD", "1", "50", nil, t0),
		wrapped(TypeUSStock, "USD", "1", "450", &robinhood, t0),
	}
	g := Group("USD", items, names)
	require.Len(t, g.Categories, 2)
	crypto := g.Categories[0]
	assert.Equal(t, TypeCrypto, crypto.AssetType)
	require.Len(t, crypto.Wrappers, 3)
	bin := crypto.Wrappers[0]
	assert.Equal(t, binance.String(), bin.Key)
	assert.Equal(t, "Binance", *bin.Wrapper)
	assert.Equal(t, 2, len(bin.Items))
	assert.True(t, d("400").Equal(bin.Value))
	assert.Equal(t, ledger.String(), crypto.Wrappers[1].Key)
	last := crypto.Wrappers[2]
	assert.Equal(t, UnassignedKey, last.Key, "unassigned sorts last")
	assert.Nil(t, last.Wrapper)
	assert.Equal(t, UnassignedLabel, groupLabel(last))
}

// TestGroupMissingAccountNameLeavesLabelEmpty: an account id with no entry in the
// names map (e.g. it was deleted) still groups correctly, just without a label.
func TestGroupMissingAccountName(t *testing.T) {
	acc := uuid.New()
	g := Group("USD", []Item{wrapped(TypeCrypto, "USD", "1", "100", &acc, now)}, nil)
	require.Len(t, g.Categories, 1)
	require.Len(t, g.Categories[0].Wrappers, 1)
	w := g.Categories[0].Wrappers[0]
	assert.Equal(t, acc.String(), w.Key)
	require.NotNil(t, w.AccountID)
	assert.Equal(t, acc, *w.AccountID)
	assert.Nil(t, w.Wrapper)
}

func TestGroupSumsEqualTheSummaryAndPercentagesAddUp(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	items := []Item{
		wrapped(TypeCrypto, "USD", "1", "300", &a, now),
		wrapped(TypeCrypto, "USD", "1", "100", &b, now),
		wrapped(TypeCrypto, "USD", "1", "100", nil, now),
		wrapped(TypeUSStock, "USD", "1", "500", &c, now),
		wrapped(TypeGlobalETF, "USD", "1", "0.01", &c, now),
	}
	var vals []Valuation
	for _, it := range items {
		vals = append(vals, it.Valuation)
	}
	sum := Summarize("USD", vals)
	g := Group("USD", items, nil)
	assert.True(t, sum.TotalValue.Equal(g.Total.Value))
	assert.True(t, sum.TotalCost.Equal(g.Total.Cost))

	catSum, catPct := decimal.Zero, decimal.Zero
	wrapperPct := decimal.Zero
	for _, cg := range g.Categories {
		catSum = catSum.Add(cg.Value)
		catPct = catPct.Add(*cg.PctOfTotal)
		inCat, inCatPct := decimal.Zero, decimal.Zero
		for _, w := range cg.Wrappers {
			inCat = inCat.Add(w.Value)
			inCatPct = inCatPct.Add(*w.PctOfCategory)
			wrapperPct = wrapperPct.Add(*w.PctOfTotal)
		}
		assert.True(t, inCat.Equal(cg.Value), "wrappers add up to the category")
		assert.True(t, inCatPct.Equal(d("100")), "%s pctOfCategory: %s", cg.AssetType, inCatPct)
	}
	assert.True(t, catSum.Equal(g.Total.Value))
	assert.True(t, catPct.Equal(d("100")), catPct.String())
	assert.True(t, wrapperPct.Equal(d("100")), wrapperPct.String())
}

func TestGroupLeavesOutItemsWithoutFXAndWarns(t *testing.T) {
	bibit := uuid.New()
	good := wrapped(TypeMutualFund, "USD", "1", "100", &bibit, now)
	i := inv(TypeMutualFund, "EUR", "1", "0", "50", "0") // no EUR rate in the context
	i.AccountID = uuid.NullUUID{UUID: bibit, Valid: true}
	noFX := Item{Investment: i, Valuation: Value(i, nil, ctx("USD", true, usdIDR, nil), now)}
	require.Nil(t, noFX.Valuation.Base)
	g := Group("USD", []Item{good, noFX}, nil)
	require.Len(t, g.Warnings, 1)
	w := g.Categories[0].Wrappers[0]
	assert.Equal(t, 2, len(w.Items), "listed")
	assert.True(t, d("100").Equal(w.Value), "but not summed")
	assert.True(t, d("100").Equal(g.Total.Value))
}

func TestGroupOfNothingAndOfZeroValues(t *testing.T) {
	g := Group("USD", nil, nil)
	assert.Empty(t, g.Categories)
	assert.True(t, g.Total.Value.IsZero())
	assert.Nil(t, g.Total.UnrealizedPLPct)

	acc := uuid.New()
	z := Group("USD", []Item{wrapped(TypeCrypto, "USD", "0", "10", &acc, now)}, nil)
	require.Len(t, z.Categories, 1)
	assert.Nil(t, z.Categories[0].PctOfTotal, "null when the denominator is 0")
	assert.Nil(t, z.Categories[0].Wrappers[0].PctOfCategory)
}

func TestItemPcts(t *testing.T) {
	items := []Item{
		wrapped(TypeCrypto, "USD", "1", "1", nil, now),
		wrapped(TypeCrypto, "USD", "1", "1", nil, now),
		wrapped(TypeCrypto, "USD", "1", "1", nil, now),
	}
	sum := decimal.Zero
	for _, p := range ItemPcts(items) {
		sum = sum.Add(*p)
	}
	assert.True(t, sum.Equal(d("100")))
}

func TestGroupWrapperPnlAddsUpToTheCategoryAndTotal(t *testing.T) {
	robinhood, ibkr := uuid.New(), uuid.New()
	mk := func(acc *uuid.UUID, qty, avg, price string) Item {
		i := inv(TypeUSStock, "USD", qty, avg, price, "0")
		if acc != nil {
			i.AccountID = uuid.NullUUID{UUID: *acc, Valid: true}
		}
		i.UpdatedAt = now
		return Item{Investment: i, Valuation: Value(i, nil, ctx("USD", true, usdIDR, nil), now)}
	}
	items := []Item{
		mk(&robinhood, "3", "10.01", "12.337"),
		mk(&robinhood, "7", "3.33", "2.111"),
		mk(&ibkr, "1", "100", "90.005"),
		mk(nil, "2", "1.1", "1.7"),
	}
	g := Group("USD", items, nil)
	require.Len(t, g.Categories, 1)
	cat := g.Categories[0]
	pl, cost := decimal.Zero, decimal.Zero
	for _, w := range cat.Wrappers {
		pl = pl.Add(w.UnrealizedPL)
		cost = cost.Add(w.Cost)
		var itemPL decimal.Decimal
		for _, it := range w.Items {
			itemPL = itemPL.Add(it.Valuation.Base.UnrealizedPL)
		}
		assert.True(t, itemPL.Equal(w.UnrealizedPL), "wrapper pnl equals the sum of its items")
		if !w.Cost.IsZero() {
			require.NotNil(t, w.UnrealizedPLPct)
		}
	}
	assert.True(t, pl.Equal(cat.UnrealizedPL))
	assert.True(t, cost.Equal(cat.Cost))
	assert.True(t, cat.UnrealizedPL.Equal(g.Total.UnrealizedPL))
}
