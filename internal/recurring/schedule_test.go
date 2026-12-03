package recurring

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func d(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func ds(t *time.Time) string {
	if t == nil {
		return "<nil>"
	}
	return t.Format("2006-01-02")
}

func TestMonthly(t *testing.T) {
	s := Schedule{Frequency: Monthly, Start: d("2026-01-01"), DayOfMonth: 25}
	assert.Equal(t, "2026-01-25", ds(s.First(d("2026-01-01"))))
	assert.Equal(t, "2026-01-25", ds(s.First(d("2026-01-25"))), "on the day counts")
	assert.Equal(t, "2026-02-25", ds(s.First(d("2026-01-26"))))
	assert.Equal(t, "2027-01-25", ds(s.Next(d("2026-12-25"))), "rolls over the year")
	assert.Equal(t, "2026-01-25", ds(s.First(d("2020-01-01"))), "never before the start")
}

func TestMonthlyClampsToTheLastDay(t *testing.T) {
	s := Schedule{Frequency: Monthly, Start: d("2026-01-01"), DayOfMonth: 31}
	got := []string{}
	cur := s.First(d("2026-01-01"))
	for range 5 {
		got = append(got, ds(cur))
		cur = s.Next(*cur)
	}
	assert.Equal(t, []string{"2026-01-31", "2026-02-28", "2026-03-31", "2026-04-30", "2026-05-31"}, got)
	leap := Schedule{Frequency: Monthly, Start: d("2028-01-01"), DayOfMonth: 30}
	assert.Equal(t, "2028-02-29", ds(leap.First(d("2028-02-01"))))
}

func TestWeekly(t *testing.T) {
	s := Schedule{Frequency: Weekly, Start: d("2026-12-02")} // a Wednesday
	assert.Equal(t, "2026-12-02", ds(s.First(d("2026-12-02"))))
	assert.Equal(t, "2026-12-09", ds(s.Next(d("2026-12-02"))))
	assert.Equal(t, "2026-12-09", ds(s.First(d("2026-12-03"))))
	assert.Equal(t, "2026-12-30", ds(s.First(d("2026-12-24"))))
	assert.Equal(t, "2027-01-06", ds(s.Next(d("2026-12-30"))))
}

func TestYearly(t *testing.T) {
	s := Schedule{Frequency: Yearly, Start: d("2026-03-15")}
	assert.Equal(t, "2026-03-15", ds(s.First(d("2026-01-01"))))
	assert.Equal(t, "2027-03-15", ds(s.Next(d("2026-03-15"))))
	leap := Schedule{Frequency: Yearly, Start: d("2028-02-29")}
	assert.Equal(t, "2029-02-28", ds(leap.Next(d("2028-02-29"))), "Feb 29 runs on Feb 28 in other years")
	assert.Equal(t, "2032-02-29", ds(leap.Next(d("2031-03-01"))))
}

func TestEndDate(t *testing.T) {
	end := d("2026-03-31")
	s := Schedule{Frequency: Monthly, Start: d("2026-01-01"), DayOfMonth: 31, End: &end}
	assert.Equal(t, "2026-03-31", ds(s.First(d("2026-03-01"))), "the end date itself is included")
	require.Nil(t, s.Next(d("2026-03-31")))
	assert.Nil(t, s.First(d("2026-04-01")))
}
