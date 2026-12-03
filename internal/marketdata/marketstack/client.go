// Package marketstack is a small typed client for the Marketstack API, used for
// Indonesian (IDX) stock end-of-day prices. IDX tickers carry the ".JK" suffix
// there (BBCA.JK); this client takes and returns bare tickers (BBCA).
//
// The API key travels in the query string (the provider offers no header), so it
// is scrubbed from every error. The free plan allows about 100 calls a month:
// one call carries up to BatchSize tickers, so a daily refresh needs one call.
package marketstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// DefaultBaseURL is the Marketstack v2 host.
const DefaultBaseURL = "https://api.marketstack.com"

// Suffix is appended to a bare IDX ticker to form the Marketstack symbol.
const Suffix = ".JK"

// BatchSize is the most symbols one eod/latest call carries.
const BatchSize = 100

// Errors a caller may react to.
var (
	ErrUnauthorized = errors.New("marketstack: API key rejected")
	ErrRateLimited  = errors.New("marketstack: rate or monthly quota exceeded")
)

// Quote is the latest end-of-day bar of one ticker.
type Quote struct {
	Symbol   string // bare ticker, e.g. BBCA
	Name     string
	Price    decimal.Decimal // the close, in IDR
	Day      time.Time       // the session (UTC midnight of the trading date)
	Currency string
}

// Client talks to the Marketstack API.
type Client struct {
	BaseURL string
	apiKey  string
	http    *http.Client
}

// New builds a client; baseURL "" uses the default host.
func New(baseURL, apiKey string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, http: &http.Client{Timeout: 30 * time.Second}}
}

type response struct {
	Data []struct {
		Symbol   string       `json:"symbol"`
		Name     string       `json:"name"`
		Close    *json.Number `json:"close"`
		Date     string       `json:"date"`
		Currency string       `json:"price_currency"`
	} `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Latest returns the most recent end-of-day quote of each ticker it knows.
// Unknown tickers are simply absent from the result. Tickers are batched, one
// call per BatchSize.
func (c *Client) Latest(ctx context.Context, tickers []string) (map[string]Quote, error) {
	out := make(map[string]Quote, len(tickers))
	for start := 0; start < len(tickers); start += BatchSize {
		end := min(start+BatchSize, len(tickers))
		syms := make([]string, 0, end-start)
		for _, t := range tickers[start:end] {
			syms = append(syms, strings.ToUpper(strings.TrimSpace(t))+Suffix)
		}
		if err := c.latestBatch(ctx, syms, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Client) latestBatch(ctx context.Context, syms []string, out map[string]Quote) error {
	q := url.Values{"access_key": {c.apiKey}, "symbols": {strings.Join(syms, ",")}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/v2/eod/latest?"+q.Encode(), nil)
	if err != nil {
		return c.scrub(err)
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return c.scrub(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return c.scrub(err)
	}
	var r response
	_ = json.Unmarshal(body, &r)
	if r.Error != nil {
		switch r.Error.Code {
		case "no_valid_symbols_provided":
			return nil // none of the tickers exist
		case "invalid_access_key", "missing_access_key", "inactive_user":
			return ErrUnauthorized
		case "usage_limit_reached", "rate_limit_reached":
			return ErrRateLimited
		}
		return fmt.Errorf("marketstack: %s", r.Error.Code)
	}
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return ErrUnauthorized
	case res.StatusCode == http.StatusTooManyRequests:
		return ErrRateLimited
	case res.StatusCode != http.StatusOK:
		return fmt.Errorf("marketstack: HTTP %d", res.StatusCode)
	}
	for _, d := range r.Data {
		if d.Close == nil {
			continue
		}
		price, err := decimal.NewFromString(d.Close.String())
		if err != nil || price.Sign() <= 0 {
			continue
		}
		day, err := time.Parse("2006-01-02T15:04:05-0700", d.Date)
		if err != nil {
			continue
		}
		ticker := strings.TrimSuffix(strings.ToUpper(d.Symbol), Suffix)
		cur := d.Currency
		if cur == "" {
			cur = "IDR"
		}
		out[ticker] = Quote{Symbol: ticker, Name: d.Name, Price: price, Day: day.UTC(), Currency: cur}
	}
	return nil
}

func (c *Client) scrub(err error) error {
	if c.apiKey == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), c.apiKey, "[redacted]"))
}
