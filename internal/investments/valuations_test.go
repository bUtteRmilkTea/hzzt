package investments

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/JonathanRainee/hzzt/internal/db/sqlc"
)

func TestParseNAV(t *testing.T) {
	for in, want := range map[string]string{"1534.20": "1534.2", "1,534.20": "1534.2", "1,234,567": "1234567", "0": "0", " 12.5 ": "12.5"} {
		got, err := parseNAV(in)
		require.NoError(t, err, in)
		assert.True(t, d(want).Equal(got), in)
	}
	for _, in := range []string{"", "abc", "1,53", "1,5000", "1e3", "-1,000", ",100"} {
		if v, err := parseNAV(in); err == nil {
			t.Errorf("%q should fail, got %s", in, v)
		}
	}
}

func TestNavAgeDays(t *testing.T) {
	now := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)
	fund := func(details string) sqlc.Investment {
		return sqlc.Investment{AssetType: TypeMutualFund, Details: []byte(details)}
	}
	got := navAgeDays(fund(`{"fundType":"EQUITY","navDate":"2026-10-14"}`), now)
	require.NotNil(t, got)
	assert.Equal(t, 41, *got)
	assert.Nil(t, navAgeDays(fund(`{"fundType":"EQUITY"}`), now), "no NAV date")
	assert.Nil(t, navAgeDays(fund(`{"fundType":"EQUITY","navDate":"soon"}`), now), "not a date")
	assert.Nil(t, navAgeDays(sqlc.Investment{AssetType: TypeCrypto, Details: []byte(`{"navDate":"2026-10-14"}`)}, now), "only mutual funds")
	future := navAgeDays(fund(`{"fundType":"EQUITY","navDate":"2026-12-01"}`), now)
	require.NotNil(t, future)
	assert.Zero(t, *future, "never negative")
}

func TestBuildRowsPnlAndChangeExcludeThePositionChange(t *testing.T) {
	list := []sqlc.InvestmentValuation{ // newest first
		{Nav: d("130"), Quantity: d("20"), CostBasis: d("2200"), Value: d("2600")},
		{Nav: d("110"), Quantity: d("10"), CostBasis: d("1000"), Value: d("1100")},
		{Nav: d("0"), Quantity: d("10"), CostBasis: d("0"), Value: d("0")},
	}
	rows := buildRows(list)
	assert.True(t, rows[0].IsLatest)
	assert.True(t, d("400").Equal(rows[0].PnL))
	assert.True(t, d("400").Equal(rows[0].ChangeValue), "(130-110) x 20")
	require.NotNil(t, rows[0].ChangePct)
	assert.Equal(t, "18.18", rows[0].ChangePct.StringFixed(2))
	assert.True(t, d("1100").Equal(rows[1].ChangeValue), "(110-0) x 10")
	assert.Nil(t, rows[1].ChangePct, "previous NAV is 0")
	assert.False(t, rows[2].HasChange)
	assert.Nil(t, rows[2].PnLPct, "cost 0")
}

func TestParsePnL(t *testing.T) {
	for in, want := range map[string]string{"250": "250", "-250": "-250", "+1,250,000.50": "1250000.5", "-1,000": "-1000", " - 5 ": "-5", "0": "0"} {
		got, err := parsePnL(in)
		require.NoError(t, err, in)
		assert.True(t, d(want).Equal(got), "%s -> %s", in, got)
	}
	for _, in := range []string{"", "-", "abc", "1,5", "--5", "1e3"} {
		if v, err := parsePnL(in); err == nil {
			t.Errorf("%q should fail, got %s", in, v)
		}
	}
}

func TestResolvePnL(t *testing.T) {
	nav, value, err := resolvePnL(d("10"), d("1000"), d("250"))
	require.NoError(t, err)
	assert.True(t, d("1250").Equal(value))
	assert.True(t, d("125").Equal(nav))

	nav, value, err = resolvePnL(d("3"), d("1000"), d("0"))
	require.NoError(t, err)
	assert.True(t, d("1000").Equal(value), "the value is exact, not quantity x rounded nav")
	assert.Equal(t, "333.33333333", nav.String())

	_, value, err = resolvePnL(d("10"), d("1000"), d("-1000"))
	require.NoError(t, err)
	assert.True(t, value.IsZero(), "losing the whole cost is allowed")

	_, _, err = resolvePnL(d("10"), d("1000"), d("-1000.01"))
	assert.ErrorContains(t, err, "larger than the cost")
	_, _, err = resolvePnL(d("0"), d("0"), d("5"))
	assert.ErrorContains(t, err, "no units")
}
