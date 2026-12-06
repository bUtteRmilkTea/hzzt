package recurring

import "time"

// Frequencies of a plan.
const (
	Weekly  = "WEEKLY"
	Monthly = "MONTHLY"
	Yearly  = "YEARLY"
)

// Schedule is when a plan falls due. All dates are calendar dates (UTC midnight is
// used only as a carrier; no time zone is involved).
type Schedule struct {
	Frequency  string
	Start      time.Time // first possible date; WEEKLY repeats on its weekday, YEARLY on its month and day
	DayOfMonth int       // MONTHLY only, 1..31; a short month runs on its last day
	End        *time.Time
}

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func daysIn(y int, m time.Month) int { return date(y, m+1, 0).Day() }

// clampedDate is day d of the month, or the month's last day when it is shorter.
func clampedDate(y int, m time.Month, d int) time.Time { return date(y, m, min(d, daysIn(y, m))) }

// First is the first occurrence on or after from (and not before Start); nil when it would pass End.
func (s Schedule) First(from time.Time) *time.Time {
	if from.Before(s.Start) {
		from = s.Start
	}
	return s.limit(s.onOrAfter(from))
}

// Next is the occurrence strictly after d; nil when it would pass End.
func (s Schedule) Next(d time.Time) *time.Time {
	return s.First(d.AddDate(0, 0, 1))
}

func (s Schedule) limit(t time.Time) *time.Time {
	if s.End != nil && t.After(*s.End) {
		return nil
	}
	return &t
}

func (s Schedule) onOrAfter(from time.Time) time.Time {
	switch s.Frequency {
	case Weekly:
		delta := (int(s.Start.Weekday()) - int(from.Weekday()) + 7) % 7
		return from.AddDate(0, 0, delta)
	case Monthly:
		c := clampedDate(from.Year(), from.Month(), s.DayOfMonth)
		if c.Before(from) {
			c = clampedDate(from.Year(), from.Month()+1, s.DayOfMonth)
		}
		return c
	default: // Yearly
		c := clampedDate(from.Year(), s.Start.Month(), s.Start.Day())
		if c.Before(from) {
			c = clampedDate(from.Year()+1, s.Start.Month(), s.Start.Day())
		}
		return c
	}
}
