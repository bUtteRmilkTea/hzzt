//go:build e2e

package e2e

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func accPartsURL(sid, id string) string { return accURL(sid, "/", id, "/participants") }

func (s *TestServer) accPut(u session, sid, id string, list ...map[string]any) Response {
	return s.Do(http.MethodPut, accPartsURL(sid, id), map[string]any{"participants": list}, bearer(u.AccessToken))
}

func (s *TestServer) accMustPut(u session, sid, id string, list ...map[string]any) participantsResp {
	s.t.Helper()
	res := s.accPut(u, sid, id, list...)
	require.Equal(s.t, http.StatusOK, res.Status, string(res.Body))
	var out participantsResp
	res.JSON(s.t, &out)
	return out
}

func (s *TestServer) accInvitations(u session) []struct {
	ParticipantID string `json:"participantId"`
	OwnerName     string `json:"ownerName"`
	Account       struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"account"`
	ShareBps int `json:"shareBps"`
} {
	s.t.Helper()
	res := s.Get("/api/v1/me/shared-investment-account-invitations", bearer(u.AccessToken))
	require.Equal(s.t, http.StatusOK, res.Status, string(res.Body))
	var out []struct {
		ParticipantID string `json:"participantId"`
		OwnerName     string `json:"ownerName"`
		Account       struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"account"`
		ShareBps int `json:"shareBps"`
	}
	res.JSON(s.t, &out)
	return out
}

func (s *TestServer) accAccept(u session, id, space string) Response {
	return s.Do(http.MethodPost, "/api/v1/me/shared-investment-account-invitations/"+id+"/accept", map[string]any{"spaceId": space}, bearer(u.AccessToken))
}

func TestInvestmentAccountCRUD(t *testing.T) {
	s := NewTestServer(t)
	e := newInvEnv(s)

	acc := s.newAccount(e.u, e.sid, "Binance", "EXCHANGE")
	assert.Equal(t, "OWNER", acc.Ownership)
	assert.Equal(t, 10000, acc.MyShareBps)

	t.Run("list includes the new account", func(t *testing.T) {
		l := s.listAccounts(e.u, e.sid)
		require.Len(t, l.Items, 1)
		assert.Equal(t, acc.ID, l.Items[0].ID)
	})

	t.Run("names are unique per space, case-insensitive", func(t *testing.T) {
		res := s.Do(http.MethodPost, accURL(e.sid), map[string]any{"name": "binance", "kind": "EXCHANGE"}, bearer(e.u.AccessToken))
		require.Equal(t, http.StatusConflict, res.Status, string(res.Body))
		assert.Equal(t, "ACCOUNT_NAME_TAKEN", errCode(t, res))
	})

	t.Run("holding count and combined value update as investments are added", func(t *testing.T) {
		e.must(crypto("Bitcoin", acc.ID, "1", "100"))
		e.must(crypto("Ether", acc.ID, "2", "50"))
		got := s.getAccount(e.u, e.sid, acc.ID)
		assert.Equal(t, 2, got.Holdings)
		assert.True(t, decimal.RequireFromString("200").Equal(decimal.RequireFromString(got.Value)))
	})

	t.Run("rename", func(t *testing.T) {
		res := s.Do(http.MethodPatch, accURL(e.sid, "/", acc.ID), map[string]any{"name": "Binance Pro"}, bearer(e.u.AccessToken))
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		assert.Equal(t, "Binance Pro", s.getAccount(e.u, e.sid, acc.ID).Name)
	})

	t.Run("delete is refused while it holds investments; archive works instead", func(t *testing.T) {
		res := s.Do(http.MethodDelete, accURL(e.sid, "/", acc.ID), nil, bearer(e.u.AccessToken))
		require.Equal(t, http.StatusConflict, res.Status, string(res.Body))
		assert.Equal(t, "ACCOUNT_NOT_EMPTY", errCode(t, res))

		res = s.Do(http.MethodPatch, accURL(e.sid, "/", acc.ID), map[string]any{"archived": true}, bearer(e.u.AccessToken))
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		assert.NotNil(t, s.getAccount(e.u, e.sid, acc.ID).ArchivedAt)

		res = s.Do(http.MethodPatch, accURL(e.sid, "/", acc.ID), map[string]any{"archived": false}, bearer(e.u.AccessToken))
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		assert.Nil(t, s.getAccount(e.u, e.sid, acc.ID).ArchivedAt)
	})

	t.Run("delete succeeds once empty", func(t *testing.T) {
		empty := s.newAccount(e.u, e.sid, "Empty", "FUNDS")
		res := s.Do(http.MethodDelete, accURL(e.sid, "/", empty.ID), nil, bearer(e.u.AccessToken))
		assert.Equal(t, http.StatusNoContent, res.Status)
		assert.Equal(t, http.StatusNotFound, s.Get(accURL(e.sid, "/", empty.ID), bearer(e.u.AccessToken)).Status)
	})

	t.Run("not found and space scoping", func(t *testing.T) {
		assert.Equal(t, http.StatusNotFound, s.Get(accURL(e.sid, "/", uuid.NewString()), bearer(e.u.AccessToken)).Status)
		outsider := s.register("out@example.com")
		assert.Equal(t, http.StatusNotFound, s.Get(accURL(e.sid, "/", acc.ID), bearer(outsider.AccessToken)).Status)
	})
}

func TestInvestmentAccountSharing(t *testing.T) {
	s := NewTestServer(t)
	jane := s.register("jane@example.com")
	bob := s.register("bob@example.com")
	sid, bsid := spaceIDOf(jane), spaceIDOf(bob)
	e := &invEnv{s: s, u: jane, sid: sid}

	acc := s.newAccount(jane, sid, "Binance", "EXCHANGE")
	e.must(crypto("Bitcoin", acc.ID, "1", "700"))
	e.must(crypto("Ether", acc.ID, "1", "300"))

	out := s.accMustPut(jane, sid, acc.ID, owner("70"), emailP("bob@example.com", "Bob", "30"))
	id := byName(out.Items, "Bob").ID

	t.Run("a non-owner member gets OWNER_ONLY", func(t *testing.T) {
		mallory := s.register("mallory@example.com")
		s.join(jane, sid, mallory)
		res := s.accPut(mallory, sid, acc.ID, owner("70"), nameP("X", "30"))
		assert.Equal(t, http.StatusForbidden, res.Status)
		assert.Equal(t, "OWNER_ONLY", errCode(t, res))
	})

	t.Run("bob sees the invitation and accepts into his own space", func(t *testing.T) {
		inv := s.accInvitations(bob)
		require.Len(t, inv, 1)
		assert.Equal(t, "Binance", inv[0].Account.Name)
		assert.Equal(t, "EXCHANGE", inv[0].Account.Kind)
		assert.Equal(t, 3000, inv[0].ShareBps)
		require.Equal(t, http.StatusOK, s.accAccept(bob, id, bsid).Status)
	})

	t.Run("bob's space sees the account read-only with his 30% of every holding", func(t *testing.T) {
		got := s.getAccount(bob, bsid, acc.ID)
		assert.Equal(t, "SHARED_IN", got.Ownership)
		assert.Equal(t, 3000, got.MyShareBps)
		assert.Equal(t, 2, got.Holdings)
		assert.True(t, decimal.RequireFromString("300").Equal(decimal.RequireFromString(got.Value)), "30%% of 1000")
	})

	t.Run("adding a new holding to the account also counts for bob", func(t *testing.T) {
		e.must(crypto("Solana", acc.ID, "1", "300"))
		got := s.getAccount(bob, bsid, acc.ID)
		assert.Equal(t, 3, got.Holdings)
		assert.True(t, decimal.RequireFromString("390").Equal(decimal.RequireFromString(got.Value)), "30%% of 1300")
	})

	t.Run("bob cannot write to it from his own space", func(t *testing.T) {
		res := s.Do(http.MethodPatch, accURL(bsid, "/", acc.ID), map[string]any{"name": "Hijacked"}, bearer(bob.AccessToken))
		assert.Equal(t, http.StatusNotFound, res.Status, "renaming is scoped to the account's own space, not owner-gated")
	})

	t.Run("moving a holding with its own participants into a shared account is refused", func(t *testing.T) {
		solo := e.must(map[string]any{"assetType": "CRYPTO", "name": "Dogecoin", "symbol": "DOGE", "quantity": "1", "avgBuyPrice": "1", "manualPrice": "1", "priceMode": "MANUAL"})
		soloOut := e.s.Do(http.MethodPut, invURL(e.sid, "/", solo.ID, "/participants"),
			map[string]any{"participants": []map[string]any{owner("60"), nameP("Friend", "40")}}, bearer(jane.AccessToken))
		require.Equal(t, http.StatusOK, soloOut.Status, string(soloOut.Body))
		res := e.patch(solo.ID, map[string]any{"accountId": acc.ID})
		assert.Equal(t, http.StatusConflict, res.Status, string(res.Body))
		assert.Equal(t, "INVESTMENT_HAS_PARTICIPANTS", errCode(t, res))
	})

	t.Run("net worth: owner's space counts 70%%, bob's space counts his 30%%, no double count", func(t *testing.T) {
		janeNW := s.networth(jane, sid)
		require.NotNil(t, janeNW.Investments)
		// 70% of the 1300 Binance account, plus Jane's 60% of the separately-shared 1-value Dogecoin (0.60).
		assert.True(t, decimal.RequireFromString("910.60").Equal(decimal.RequireFromString(janeNW.Investments.Value)), "70%% of 1300 + 60%% of 1: %s", janeNW.Investments.Value)

		bobNW := s.networth(bob, bsid)
		require.NotNil(t, bobNW.Investments)
		assert.True(t, decimal.RequireFromString("390").Equal(decimal.RequireFromString(bobNW.Investments.Value)), "30%% of 1300: %s", bobNW.Investments.Value)
	})

	t.Run("leave keeps the share but detaches bob", func(t *testing.T) {
		require.Equal(t, http.StatusNoContent, s.Do(http.MethodPost, "/api/v1/me/shared-investment-accounts/"+id+"/leave", nil, bearer(bob.AccessToken)).Status)
		assert.Equal(t, http.StatusNotFound, s.Get(accURL(bsid, "/", acc.ID), bearer(bob.AccessToken)).Status)
		res := s.Get(accPartsURL(sid, acc.ID), bearer(jane.AccessToken))
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		var ps participantsResp
		res.JSON(t, &ps)
		assert.Equal(t, 3000, byName(ps.Items, "Bob").ShareBps, "the share stays allocated")
	})

	t.Run("stop sharing returns 100%% to the owner", func(t *testing.T) {
		res := s.Do(http.MethodDelete, accPartsURL(sid, acc.ID), nil, bearer(jane.AccessToken))
		require.Equal(t, http.StatusNoContent, res.Status)
		got := s.getAccount(jane, sid, acc.ID)
		assert.False(t, got.IsShared)
	})
}
