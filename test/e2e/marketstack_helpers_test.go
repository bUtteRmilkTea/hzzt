//go:build e2e

package e2e

import (
	"context"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/JonathanRainee/hzzt/internal/marketdata/marketstack"
)

// FakeMarketstack is a controllable Marketstack provider (IDX end-of-day prices).
type FakeMarketstack struct {
	Closes map[string]string // bare ticker -> close
	Names  map[string]string
	Day    time.Time
	Err    error
	Calls  int
}

func newFakeMarketstack() *FakeMarketstack {
	return &FakeMarketstack{
		Closes: map[string]string{"BBCA": "5950", "TLKM": "2080", "GOTO": "70"},
		Names:  map[string]string{"BBCA": "PT Bank Central Asia Tbk", "TLKM": "Perusahaan Perseroan", "GOTO": "GoTo Gojek Tokopedia Tbk"},
		Day:    time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC),
	}
}

func (f *FakeMarketstack) Latest(_ context.Context, tickers []string) (map[string]marketstack.Quote, error) {
	f.Calls++
	if f.Err != nil {
		return nil, f.Err
	}
	out := map[string]marketstack.Quote{}
	for _, t := range tickers {
		t = strings.ToUpper(t)
		if c, ok := f.Closes[t]; ok {
			out[t] = marketstack.Quote{Symbol: t, Name: f.Names[t], Price: decimal.RequireFromString(c), Day: f.Day, Currency: "IDR"}
		}
	}
	return out, nil
}
