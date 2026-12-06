package manualassets

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func dd(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func TestComputeSell(t *testing.T) {
	t.Run("a partial sale takes a proportional cost", func(t *testing.T) {
		removed, gain, err := computeSell(dd("1500"), dd("2000"), dd("1000"), dd("1200"))
		require.NoError(t, err)
		assert.True(t, dd("750").Equal(removed))
		assert.True(t, dd("450").Equal(gain))
	})
	t.Run("a full sale takes all the cost, exactly", func(t *testing.T) {
		removed, gain, err := computeSell(dd("1000.00000001"), dd("3"), dd("3"), dd("1"))
		require.NoError(t, err)
		assert.True(t, dd("1000.00000001").Equal(removed), "no rounding drift on a full sale")
		assert.True(t, dd("-999.00000001").Equal(gain))
	})
	t.Run("the proportional cost is rounded to 8 places", func(t *testing.T) {
		removed, _, err := computeSell(dd("1000"), dd("3"), dd("1"), dd("0"))
		require.NoError(t, err)
		assert.Equal(t, "333.33333333", removed.String())
	})
	t.Run("more than the value, or nothing to sell, is refused", func(t *testing.T) {
		_, _, err := computeSell(dd("10"), dd("100"), dd("100.01"), dd("1"))
		assert.ErrorContains(t, err, "more than the asset is worth")
		_, _, err = computeSell(dd("0"), dd("0"), dd("1"), dd("1"))
		assert.Error(t, err)
	})
	t.Run("an asset with no cost basis sells at a full gain", func(t *testing.T) {
		removed, gain, err := computeSell(dd("0"), dd("100"), dd("40"), dd("55"))
		require.NoError(t, err)
		assert.True(t, removed.IsZero())
		assert.True(t, dd("55").Equal(gain))
	})
}
