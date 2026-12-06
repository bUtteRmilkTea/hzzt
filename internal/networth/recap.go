package networth

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/db/sqlc"
	"github.com/JonathanRainee/hzzt/internal/platform/apperror"
)

// Bounds of the months a recap carries.
const (
	DefaultRecapMonths = 12
	MaxRecapMonths     = 60
)

// MonthRow is one calendar month (UTC) of the recap, standing for the month's last known day.
type MonthRow struct {
	Month string // YYYY-MM
	Point        // the month-end point (a stored snapshot, or the live point for the current month)
	// ChangeAmount and ChangePct compare with the previous month that has data; nil for the first one
	// (ChangePct is also nil when that previous net worth is 0).
	ChangeAmount *decimal.Decimal
	ChangePct    *decimal.Decimal
}

// Recap is the month-by-month net worth of a space, newest month first.
type Recap struct {
	Currency string
	Months   []MonthRow
	// FirstMonth is the oldest month with any history at all in the window ("" when there is none).
	FirstMonth string
}

// buildRecap keeps the last point of each month of pts (ascending by date) and computes the change
// between consecutive months. It returns at most limit rows, newest first; the change of the oldest
// returned row still uses the month before it when that exists.
func buildRecap(pts []Point, limit int) []MonthRow {
	var rows []MonthRow
	for _, p := range pts {
		if len(p.Date) < 7 {
			continue
		}
		m := p.Date[:7]
		if n := len(rows); n > 0 && rows[n-1].Month == m {
			rows[n-1].Point = p // later day of the same month wins
			continue
		}
		rows = append(rows, MonthRow{Month: m, Point: p})
	}
	for i := 1; i < len(rows); i++ {
		prev, cur := rows[i-1].NetWorth, rows[i].NetWorth
		ch := cur.Sub(prev)
		rows[i].ChangeAmount = &ch
		if !prev.IsZero() {
			pct := ch.Div(prev.Abs()).Mul(decimal.NewFromInt(100)).Round(2)
			rows[i].ChangePct = &pct
		}
	}
	if limit > 0 && len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows
}

// Recap returns the last `months` calendar months of the space's net worth: each month's last stored
// snapshot (in the space's current base currency) and, for the current month, the live value.
func (s *Service) Recap(ctx context.Context, spaceID uuid.UUID, months int) (Recap, error) {
	if months == 0 {
		months = DefaultRecapMonths
	}
	if months < 1 || months > MaxRecapMonths {
		return Recap{}, apperror.Validation("Validation failed", map[string]any{"months": "must be between 1 and 60"})
	}
	today := utcDate(s.now())
	live, err := s.Compute(ctx, spaceID, nil)
	if err != nil {
		return Recap{}, err
	}
	// one month more than asked, so the oldest row can show its change
	from := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -months, 0)
	snaps, err := s.q.ListNetWorthSnapshots(ctx, sqlc.ListNetWorthSnapshotsParams{SpaceID: spaceID, FromDate: &from})
	if err != nil {
		return Recap{}, err
	}
	todayStr := today.Format("2006-01-02")
	var pts []Point
	for _, sn := range snaps {
		d := sn.Date.Format("2006-01-02")
		if strings.TrimSpace(sn.Currency) != live.Currency || d == todayStr { // another base currency; today is live
			continue
		}
		pts = append(pts, newPoint(d, sn.NetWorth, sn.Cash, sn.Investments, sn.FixedAssets, sn.Receivables, sn.Liabilities, false))
	}
	zero := decimal.Zero
	orZero := func(d *decimal.Decimal) decimal.Decimal {
		if d == nil {
			return zero
		}
		return *d
	}
	liveInv := zero
	if live.Investments != nil {
		liveInv = live.Investments.Value
	}
	pts = append(pts, newPoint(todayStr, live.NetWorth, live.Cash, liveInv, orZero(live.FixedAssets), orZero(live.Receivables), orZero(live.Liabilities), true))

	rec := Recap{Currency: live.Currency, Months: buildRecap(pts, months)}
	if n := len(rec.Months); n > 0 {
		rec.FirstMonth = rec.Months[n-1].Month
	}
	return rec, nil
}
