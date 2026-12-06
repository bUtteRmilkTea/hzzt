//go:build e2e

package e2e

import (
	"net/http"

	"github.com/stretchr/testify/require"
)

type accountBody struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Kind         string  `json:"kind"`
	Value        string  `json:"value"`
	Cost         string  `json:"cost"`
	UnrealizedPL string  `json:"unrealizedPl"`
	Currency     string  `json:"currency"`
	Holdings     int     `json:"holdings"`
	IsShared     bool    `json:"isShared"`
	ArchivedAt   *string `json:"archivedAt"`
	Ownership    string  `json:"ownership"`
	MyShareBps   int     `json:"myShareBps"`
}

type accountListBody struct {
	Items []accountBody `json:"items"`
}

func accURL(sid string, rest ...string) string {
	p := "/api/v1/spaces/" + sid + "/investment-accounts"
	for _, r := range rest {
		p += r
	}
	return p
}

func (s *TestServer) newAccount(u session, sid, name, kind string) accountBody {
	s.t.Helper()
	res := s.Do(http.MethodPost, accURL(sid), map[string]any{"name": name, "kind": kind}, bearer(u.AccessToken))
	require.Equal(s.t, http.StatusCreated, res.Status, string(res.Body))
	var a accountBody
	res.JSON(s.t, &a)
	return a
}

func (s *TestServer) getAccount(u session, sid, id string) accountBody {
	s.t.Helper()
	res := s.Get(accURL(sid, "/", id), bearer(u.AccessToken))
	require.Equal(s.t, http.StatusOK, res.Status, string(res.Body))
	var a accountBody
	res.JSON(s.t, &a)
	return a
}

func (s *TestServer) listAccounts(u session, sid string) accountListBody {
	s.t.Helper()
	res := s.Get(accURL(sid), bearer(u.AccessToken))
	require.Equal(s.t, http.StatusOK, res.Status, string(res.Body))
	var l accountListBody
	res.JSON(s.t, &l)
	return l
}
