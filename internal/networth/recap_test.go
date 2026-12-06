package networth

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pt(date string, nw int64) Point {
	return Point{Date: date, NetWorth: decimal.NewFromInt(nw)}
}

func TestBuildRecap(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		assert.Empty(t, buildRecap(nil, 12))
	})

	t.Run("one month has no change", func(t *testing.T) {
		rows := buildRecap([]Point{pt("2026-11-03", 100), pt("2026-11-18", 120)}, 12)
		require.Len(t, rows, 1)
		assert.Equal(t, "2026-11", rows[0].Month)
		assert.Equal(t, "2026-11-18", rows[0].Date, "the last day of the month wins")
		assert.Nil(t, rows[0].ChangeAmount)
		assert.Nil(t, rows[0].ChangePct)
	})

	pts := []Point{
		pt("2026-09-10", 90), pt("2026-09-30", 100),
		pt("2026-10-15", 150), pt("2026-10-31", 80),
		pt("2026-11-18", 120),
	}

	t.Run("month-end picking, change, newest first", func(t *testing.T) {
		rows := buildRecap(pts, 12)
		require.Len(t, rows, 3)
		assert.Equal(t, "2026-11", rows[0].Month)
		assert.Equal(t, "2026-10", rows[1].Month)
		assert.Equal(t, "2026-09", rows[2].Month)
		assert.Equal(t, "80", rows[1].NetWorth.String(), "Oct stands for its last day, not its peak")

		assert.Equal(t, "40", rows[0].ChangeAmount.String())
		assert.Equal(t, "50", rows[0].ChangePct.String()) // 80 -> 120
		assert.Equal(t, "-20", rows[1].ChangeAmount.String())
		assert.Equal(t, "-20", rows[1].ChangePct.String()) // 100 -> 80
		assert.Nil(t, rows[2].ChangeAmount, "the oldest month has nothing to compare with")
	})

	t.Run("limit trims the oldest, whose change still uses the month before", func(t *testing.T) {
		rows := buildRecap(pts, 2)
		require.Len(t, rows, 2)
		assert.Equal(t, "2026-10", rows[1].Month)
		require.NotNil(t, rows[1].ChangeAmount)
		assert.Equal(t, "-20", rows[1].ChangeAmount.String())
	})

	t.Run("a zero previous month gives an amount but no percent; a negative one uses its magnitude", func(t *testing.T) {
		rows := buildRecap([]Point{pt("2026-09-30", 0), pt("2026-10-31", 50), pt("2026-11-30", -50)}, 12)
		assert.Equal(t, "50", rows[1].ChangeAmount.String())
		assert.Nil(t, rows[1].ChangePct)
		assert.Equal(t, "-100", rows[0].ChangeAmount.String())
		assert.Equal(t, "-200", rows[0].ChangePct.String())
	})

	t.Run("months with no data are skipped, not zero-filled", func(t *testing.T) {
		rows := buildRecap([]Point{pt("2026-06-30", 100), pt("2026-11-18", 150)}, 12)
		require.Len(t, rows, 2)
		assert.Equal(t, "50", rows[0].ChangeAmount.String(), "compared with the previous month that has data")
	})
}
