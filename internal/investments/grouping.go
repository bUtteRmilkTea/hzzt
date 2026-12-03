package investments

import (
	"sort"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/currency"
	"github.com/JonathanRainee/hzzt/internal/platform/allocation"
)

// UnassignedKey is the key of the group of investments without an account.
const UnassignedKey = "_unassigned"

// UnassignedLabel is the display label of that group.
const UnassignedLabel = "Unassigned"

// Totals are base-currency sums of a group of investments.
type Totals struct {
	Value        decimal.Decimal
	Cost         decimal.Decimal
	UnrealizedPL decimal.Decimal
	// UnrealizedPLPct is a percentage; nil when the cost is 0.
	UnrealizedPLPct *decimal.Decimal
}

func (t *Totals) add(v *BaseValues) {
	t.Value = t.Value.Add(v.MarketValue)
	t.Cost = t.Cost.Add(v.CostBasis)
	t.UnrealizedPL = t.UnrealizedPL.Add(v.UnrealizedPL)
}

func (t *Totals) finish() {
	if !t.Cost.IsZero() {
		pct := t.UnrealizedPL.Div(t.Cost).Mul(hundred)
		t.UnrealizedPLPct = &pct
	}
}

// WrapperGroup is the investments of one asset type held in one investment account.
type WrapperGroup struct {
	// AccountID is nil for the unassigned group.
	AccountID *uuid.UUID
	// Wrapper is the account's display name; nil for the unassigned group.
	Wrapper *string
	Key     string
	Totals
	// PctOfCategory and PctOfTotal are nil when the denominator is 0.
	PctOfCategory *decimal.Decimal
	PctOfTotal    *decimal.Decimal
	Items         []Item
}

// CategoryGroup is the investments of one asset type.
type CategoryGroup struct {
	AssetType string
	Label     string
	Totals
	PctOfTotal *decimal.Decimal
	Wrappers   []WrapperGroup
}

// Grouped is a portfolio grouped by asset type, then wrapper.
type Grouped struct {
	Currency   string
	Total      Totals
	Categories []CategoryGroup
	Warnings   []currency.Warning
}

// Group groups the items by asset type and then by investment account (no account
// falls under the unassigned group). accountNames looks up an account's display name
// by id; a nil map (or a miss) just leaves the sub-group's label empty, which is fine
// for callers that only read the asset-type-level Totals. Sums use the viewer's
// base-currency figures only, so they equal Summarize over the same items; items
// without a usable FX rate are listed but left out of every sum and reported in
// Warnings. The percentages of the slices at each level add up to exactly 100.00.
func Group(baseCurrency string, items []Item, accountNames map[uuid.UUID]string) Grouped {
	vals := make([]Valuation, 0, len(items))
	for _, it := range items {
		vals = append(vals, it.Valuation)
	}
	sum := Summarize(baseCurrency, vals)
	out := Grouped{
		Currency:   sum.Currency,
		Total:      Totals{Value: sum.TotalValue, Cost: sum.TotalCost, UnrealizedPL: sum.UnrealizedPL, UnrealizedPLPct: sum.UnrealizedPLPct},
		Categories: []CategoryGroup{},
		Warnings:   sum.Warnings,
	}

	for _, meta := range Metas {
		accounts := map[string]*WrapperGroup{}
		cat := CategoryGroup{AssetType: meta.AssetType, Label: meta.Label, Wrappers: []WrapperGroup{}}
		for _, it := range items {
			if it.Investment.AssetType != meta.AssetType {
				continue
			}
			key := UnassignedKey
			var accountID *uuid.UUID
			var label *string
			if a := it.Investment.AccountID; a.Valid {
				id := a.UUID
				key, accountID = id.String(), &id
				if n, ok := accountNames[id]; ok {
					label = &n
				}
			}
			g := accounts[key]
			if g == nil {
				g = &WrapperGroup{Key: key, AccountID: accountID}
				accounts[key] = g
			}
			if label != nil {
				g.Wrapper = label
			}
			g.Items = append(g.Items, it)
			if v := it.Valuation.Base; v != nil {
				g.add(v)
				cat.add(v)
			}
		}
		if len(accounts) == 0 {
			continue
		}
		for _, g := range accounts {
			g.finish()
			cat.Wrappers = append(cat.Wrappers, *g)
		}
		sort.SliceStable(cat.Wrappers, func(i, j int) bool {
			a, b := cat.Wrappers[i], cat.Wrappers[j]
			if (a.Key == UnassignedKey) != (b.Key == UnassignedKey) {
				return b.Key == UnassignedKey
			}
			if c := a.Value.Cmp(b.Value); c != 0 {
				return c > 0
			}
			return a.Key < b.Key
		})
		cat.finish()
		out.Categories = append(out.Categories, cat)
	}

	// percentages: wrappers within their category, and wrappers/categories of the grand total
	catVals := make([]decimal.Decimal, len(out.Categories))
	var allWrappers []*WrapperGroup
	var allVals []decimal.Decimal
	for ci := range out.Categories {
		cat := &out.Categories[ci]
		catVals[ci] = cat.Value
		in := make([]decimal.Decimal, len(cat.Wrappers))
		for wi := range cat.Wrappers {
			in[wi] = cat.Wrappers[wi].Value
			allWrappers = append(allWrappers, &cat.Wrappers[wi])
			allVals = append(allVals, cat.Wrappers[wi].Value)
		}
		for wi, p := range allocation.SplitPct(in) {
			cat.Wrappers[wi].PctOfCategory = p
		}
	}
	for ci, p := range allocation.SplitPct(catVals) {
		out.Categories[ci].PctOfTotal = p
	}
	for wi, p := range allocation.SplitPct(allVals) {
		allWrappers[wi].PctOfTotal = p
	}
	return out
}

// ItemPcts returns each item's share of the portfolio's base-currency value as
// percentages summing to exactly 100.00; nil for an item without a base value, or
// for all when the total is 0.
func ItemPcts(items []Item) []*decimal.Decimal {
	idx := make([]int, 0, len(items))
	vals := make([]decimal.Decimal, 0, len(items))
	for i, it := range items {
		if it.Valuation.Base != nil {
			idx = append(idx, i)
			vals = append(vals, it.Valuation.Base.MarketValue)
		}
	}
	out := make([]*decimal.Decimal, len(items))
	for k, p := range allocation.SplitPct(vals) {
		out[idx[k]] = p
	}
	return out
}

// groupLabel is the wrapper's display label, or "Unassigned".
func groupLabel(g WrapperGroup) string {
	if g.Wrapper != nil {
		return *g.Wrapper
	}
	return UnassignedLabel
}
