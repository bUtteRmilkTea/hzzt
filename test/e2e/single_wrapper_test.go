//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The legacy exchangeOrWallet/broker/platform detail fields are gone from the metadata,
// still accepted from an old client for compatibility, but never stored or returned —
// accountId (a real investment_accounts entity, P18) is now the only place a broker or
// exchange is kept.
func TestSingleWrapperField(t *testing.T) {
	s := NewTestServer(t)
	e := newInvEnv(s)

	t.Run("metadata no longer lists the three fields and keeps the listing exchange", func(t *testing.T) {
		res := s.Get("/api/v1/investment-types", bearer(e.u.AccessToken))
		require.Equal(t, http.StatusOK, res.Status)
		var metas []struct {
			AssetType    string `json:"assetType"`
			DetailFields []struct {
				Name     string `json:"name"`
				Label    string `json:"label"`
				Required bool   `json:"required"`
			} `json:"detailFields"`
		}
		res.JSON(t, &metas)
		require.Len(t, metas, 5)
		for _, m := range metas {
			for _, f := range m.DetailFields {
				assert.NotContains(t, []string{"exchangeOrWallet", "broker", "platform"}, f.Name, m.AssetType)
				if f.Name == "exchange" {
					assert.Equal(t, "Listing exchange", f.Label)
					assert.True(t, f.Required, "exchange stays required for "+m.AssetType)
				}
			}
		}
	})

	t.Run("old details key is stripped, not stored, and derives no accountId", func(t *testing.T) {
		got := e.must(map[string]any{"assetType": "ID_STOCK", "name": "BCA", "symbol": "BBCA", "avgBuyPrice": "9000", "manualPrice": "9500",
			"details": map[string]any{"broker": "Stockbit", "lots": 1}})
		assert.Nil(t, got.AccountID)
		assert.NotContains(t, got.Details, "broker")
		var n int
		require.NoError(t, s.Tx.QueryRow(context.Background(), `SELECT count(*) FROM investments WHERE details ?| array['exchangeOrWallet','platform','broker']`).Scan(&n))
		assert.Zero(t, n)
	})

	t.Run("exchange stays required for a US stock", func(t *testing.T) {
		res := e.post(map[string]any{"assetType": "US_STOCK", "name": "Apple", "symbol": "AAPL", "quantity": "1", "details": map[string]any{}})
		assert.Equal(t, http.StatusBadRequest, res.Status)
	})
}
