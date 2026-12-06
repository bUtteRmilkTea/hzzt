package marketstack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testKey = "ms-test-secret-0123456789"

// Shape copied from a real eod/latest response (unknown tickers are simply absent).
const latestFixture = `{"pagination":{"limit":100,"offset":0,"count":3,"total":3},"data":[
 {"open":6175.0,"close":5950.0,"price_currency":"IDR","name":"PT Bank Central Asia Tbk","symbol":"BBCA.JK","exchange":"XIDX","date":"2026-12-03T00:00:00+0000"},
 {"close":2080.0,"name":"Perusahaan Perseroan","symbol":"TLKM.JK","date":"2026-12-03T00:00:00+0000"},
 {"close":null,"symbol":"NULL.JK","date":"2026-12-03T00:00:00+0000"}]}`

func serve(t *testing.T, status int, body string, calls *atomic.Int32) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		assert.Equal(t, "/v2/eod/latest", r.URL.Path)
		assert.Equal(t, testKey, r.URL.Query().Get("access_key"))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, testKey)
}

func TestLatestParsesQuotes(t *testing.T) {
	got, err := serve(t, 200, latestFixture, nil).Latest(context.Background(), []string{"bbca", "TLKM", "NULL", "NOPE"})
	require.NoError(t, err)
	require.Len(t, got, 2, "a null close and an unknown ticker are skipped")
	assert.Equal(t, "5950", got["BBCA"].Price.String())
	assert.Equal(t, "PT Bank Central Asia Tbk", got["BBCA"].Name)
	assert.Equal(t, "IDR", got["BBCA"].Currency)
	assert.Equal(t, "2026-12-03", got["BBCA"].Day.Format("2006-01-02"))
	assert.Equal(t, "IDR", got["TLKM"].Currency, "a missing currency defaults to IDR")
}

func TestLatestBatchesAt100(t *testing.T) {
	var calls atomic.Int32
	c := serve(t, 200, `{"data":[]}`, &calls)
	tickers := make([]string, 250)
	for i := range tickers {
		tickers[i] = "T" + strings.Repeat("A", i%5+1)
	}
	_, err := c.Latest(context.Background(), tickers)
	require.NoError(t, err)
	assert.EqualValues(t, 3, calls.Load())
}

func TestLatestErrors(t *testing.T) {
	ctx := context.Background()
	got, err := serve(t, 422, `{"error":{"code":"no_valid_symbols_provided","message":"x"}}`, nil).Latest(ctx, []string{"ZZZZ"})
	require.NoError(t, err, "no valid ticker is an empty result, not a failure")
	assert.Empty(t, got)

	_, err = serve(t, 401, `{"error":{"code":"invalid_access_key","message":"x"}}`, nil).Latest(ctx, []string{"BBCA"})
	assert.ErrorIs(t, err, ErrUnauthorized)
	_, err = serve(t, 429, `{"error":{"code":"usage_limit_reached","message":"x"}}`, nil).Latest(ctx, []string{"BBCA"})
	assert.ErrorIs(t, err, ErrRateLimited)
	_, err = serve(t, 500, `oops`, nil).Latest(ctx, []string{"BBCA"})
	assert.Error(t, err)
}

func TestKeyNeverLeaksInErrors(t *testing.T) {
	c := New("http://127.0.0.1:1", testKey) // refused connection: the error carries the URL
	_, err := c.Latest(context.Background(), []string{"BBCA"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testKey)
}
