//go:build e2e

package e2e

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type planBody struct {
	ID             string  `json:"id"`
	Kind           string  `json:"kind"`
	Name           string  `json:"name"`
	Amount         string  `json:"amount"`
	WalletID       string  `json:"walletId"`
	WalletName     string  `json:"walletName"`
	WalletCurrency string  `json:"walletCurrency"`
	WalletDeleted  bool    `json:"walletDeleted"`
	CategoryID     *string `json:"categoryId"`
	CategoryName   *string `json:"categoryName"`
	Frequency      string  `json:"frequency"`
	DayOfMonth     *int    `json:"dayOfMonth"`
	StartDate      string  `json:"startDate"`
	EndDate        *string `json:"endDate"`
	NextDueDate    *string `json:"nextDueDate"`
	Status         string  `json:"status"`
	IsActive       bool    `json:"isActive"`
	IsDue          bool    `json:"isDue"`
}

type planList struct {
	Items    []planBody `json:"items"`
	DueCount int        `json:"dueCount"`
}

func planURL(sid string, rest ...string) string {
	u := "/api/v1/spaces/" + sid + "/recurring-plans"
	for _, r := range rest {
		u += r
	}
	return u
}

func (w *world) plan(body map[string]any) planBody {
	w.s.t.Helper()
	res := w.s.Do(http.MethodPost, planURL(w.sid), body, bearer(w.u.AccessToken))
	require.Equal(w.s.t, http.StatusCreated, res.Status, string(res.Body))
	var p planBody
	res.JSON(w.s.t, &p)
	return p
}

func (w *world) planAct(id, action string, body map[string]any) Response {
	if body == nil {
		body = map[string]any{}
	}
	return w.s.Do(http.MethodPost, planURL(w.sid, "/", id, action), body, bearer(w.u.AccessToken))
}

func (w *world) plans() planList {
	w.s.t.Helper()
	res := w.s.Get(planURL(w.sid), bearer(w.u.AccessToken))
	require.Equal(w.s.t, http.StatusOK, res.Status, string(res.Body))
	var l planList
	res.JSON(w.s.t, &l)
	return l
}

func (w *world) walletBal(id string) string {
	for _, x := range w.s.walletList(w.u, w.sid).Items {
		if x.ID == id {
			return dec(x.Balance).String()
		}
	}
	return ""
}

func salary(w *world, extra ...any) map[string]any {
	return clone(map[string]any{"kind": "INCOME", "name": "Salary", "amount": "300", "walletId": w.a.ID,
		"categoryId": w.cat["Salary"], "frequency": "MONTHLY", "dayOfMonth": 25, "startDate": "2026-12-01"}, extra...)
}

func TestRecurringPlanLifecycle(t *testing.T) {
	s := NewTestServer(t)
	w := newWorld(t, s) // Wallet A = 1000, Wallet B = 500
	s.Clock.Set(time.Date(2026, 12, 3, 5, 0, 0, 0, time.UTC))

	var p planBody
	t.Run("a salary plan starts counting from today and is not due before its day", func(t *testing.T) {
		p = w.plan(salary(w))
		assert.Equal(t, "INCOME", p.Kind)
		assert.Equal(t, "2026-12-25", *p.NextDueDate)
		assert.Equal(t, "ACTIVE", p.Status)
		assert.False(t, p.IsDue)
		assert.Equal(t, "Wallet A", p.WalletName)
		assert.Equal(t, "Salary", *p.CategoryName)
		l := w.plans()
		assert.Len(t, l.Items, 1)
		assert.Zero(t, l.DueCount)
	})

	t.Run("confirming before the due day is refused", func(t *testing.T) {
		res := w.planAct(p.ID, "/confirm", nil)
		require.Equal(t, http.StatusUnprocessableEntity, res.Status)
		assert.Equal(t, "RECURRING_NOT_DUE", errCode(t, res))
		assert.Equal(t, "1000", w.walletBal(w.a.ID))
	})

	t.Run("on the due day it is due; confirm posts an INCOME to the wallet and advances", func(t *testing.T) {
		s.Clock.Set(time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC))
		l := w.plans()
		assert.Equal(t, 1, l.DueCount)
		assert.True(t, l.Items[0].IsDue)

		res := w.planAct(p.ID, "/confirm", nil)
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		var out struct {
			Plan          planBody `json:"plan"`
			TransactionID string   `json:"transactionId"`
		}
		res.JSON(t, &out)
		assert.NotEmpty(t, out.TransactionID)
		assert.Equal(t, "2027-01-25", *out.Plan.NextDueDate)
		assert.False(t, out.Plan.IsDue)
		assert.Equal(t, "1300", w.walletBal(w.a.ID))
		tx := s.walletTxns(w.a.ID)
		assert.Equal(t, "INCOME", tx[len(tx)-1].Type)
		assert.Equal(t, "Salary", tx[len(tx)-1].Title)

		again := w.planAct(p.ID, "/confirm", nil)
		assert.Equal(t, http.StatusUnprocessableEntity, again.Status, "a double click cannot post the same occurrence twice")
		assert.Equal(t, "1300", w.walletBal(w.a.ID))
	})

	t.Run("an amount override applies to one occurrence only", func(t *testing.T) {
		s.Clock.Set(time.Date(2027, 1, 26, 5, 0, 0, 0, time.UTC))
		res := w.planAct(p.ID, "/confirm", map[string]any{"amount": "350"})
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		assert.Equal(t, "1650", w.walletBal(w.a.ID))
		assert.Equal(t, "300", w.plans().Items[0].Amount, "the plan's amount is unchanged")
		bad := w.planAct(p.ID, "/confirm", map[string]any{"amount": "-1"})
		assert.Equal(t, http.StatusBadRequest, bad.Status)
	})

	t.Run("skip moves past an occurrence without posting", func(t *testing.T) {
		s.Clock.Set(time.Date(2027, 2, 25, 5, 0, 0, 0, time.UTC))
		res := w.planAct(p.ID, "/skip", nil)
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		var got planBody
		res.JSON(t, &got)
		assert.Equal(t, "2027-03-25", *got.NextDueDate)
		assert.Equal(t, "1650", w.walletBal(w.a.ID))
	})

	t.Run("a paused plan is never due and cannot act; resuming skips what was missed", func(t *testing.T) {
		pause := s.Do(http.MethodPatch, planURL(w.sid, "/", p.ID), map[string]any{"isActive": false}, bearer(w.u.AccessToken))
		require.Equal(t, http.StatusOK, pause.Status, string(pause.Body))
		s.Clock.Set(time.Date(2027, 4, 10, 5, 0, 0, 0, time.UTC))
		l := w.plans()
		assert.Equal(t, "PAUSED", l.Items[0].Status)
		assert.Zero(t, l.DueCount)
		res := w.planAct(p.ID, "/confirm", nil)
		assert.Equal(t, "RECURRING_PLAN_PAUSED", errCode(t, res))

		resume := s.Do(http.MethodPatch, planURL(w.sid, "/", p.ID), map[string]any{"isActive": true}, bearer(w.u.AccessToken))
		require.Equal(t, http.StatusOK, resume.Status, string(resume.Body))
		var got planBody
		resume.JSON(t, &got)
		assert.Equal(t, "2027-04-25", *got.NextDueDate, "March's occurrence was missed while paused and is not owed")
		assert.False(t, got.IsDue)
	})

	t.Run("delete removes the plan but not what it posted", func(t *testing.T) {
		assert.Equal(t, http.StatusNoContent, s.Do(http.MethodDelete, planURL(w.sid, "/", p.ID), nil, bearer(w.u.AccessToken)).Status)
		assert.Empty(t, w.plans().Items)
		assert.Equal(t, http.StatusNotFound, s.Get(planURL(w.sid, "/", p.ID), bearer(w.u.AccessToken)).Status)
		assert.Equal(t, "1650", w.walletBal(w.a.ID))
	})
}

func TestRecurringExpenseAndEnding(t *testing.T) {
	s := NewTestServer(t)
	w := newWorld(t, s)
	s.Clock.Set(time.Date(2026, 12, 3, 5, 0, 0, 0, time.UTC))

	rent := w.plan(map[string]any{"kind": "EXPENSE", "name": "Rent", "amount": "200", "walletId": w.b.ID, "categoryId": w.cat["Subscriptions"],
		"frequency": "MONTHLY", "dayOfMonth": 31, "endDate": "2027-01-31"})
	assert.Equal(t, "2026-12-31", *rent.NextDueDate)

	s.Clock.Set(time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC))
	require.Equal(t, http.StatusOK, w.planAct(rent.ID, "/confirm", nil).Status)
	assert.Equal(t, "300", w.walletBal(w.b.ID), "an EXPENSE plan pays out of its wallet")
	tx := s.walletTxns(w.b.ID)
	assert.Equal(t, "EXPENSE", tx[len(tx)-1].Type)

	s.Clock.Set(time.Date(2027, 1, 31, 8, 0, 0, 0, time.UTC))
	res := w.planAct(rent.ID, "/confirm", nil)
	require.Equal(t, http.StatusOK, res.Status, string(res.Body))
	var out struct {
		Plan planBody `json:"plan"`
	}
	res.JSON(t, &out)
	assert.Nil(t, out.Plan.NextDueDate, "the end date has passed: no more occurrences")
	assert.Equal(t, "ENDED", out.Plan.Status)
	assert.Equal(t, "RECURRING_PLAN_ENDED", errCode(t, w.planAct(rent.ID, "/confirm", nil)))
	assert.Equal(t, "100", w.walletBal(w.b.ID))

	t.Run("extending the end date brings it back", func(t *testing.T) {
		r := s.Do(http.MethodPatch, planURL(w.sid, "/", rent.ID), map[string]any{"endDate": nil}, bearer(w.u.AccessToken))
		require.Equal(t, http.StatusOK, r.Status, string(r.Body))
		var got planBody
		r.JSON(t, &got)
		assert.Equal(t, "2027-02-28", *got.NextDueDate, "the 31st was already handled today; a short month runs on its last day")
	})
}

func TestRecurringValidation(t *testing.T) {
	s := NewTestServer(t)
	w := newWorld(t, s)
	post := func(body map[string]any) Response {
		return s.Do(http.MethodPost, planURL(w.sid), body, bearer(w.u.AccessToken))
	}
	for name, body := range map[string]map[string]any{
		"zero amount":       salary(w, "amount", "0"),
		"empty name":        salary(w, "name", " "),
		"bad kind":          salary(w, "kind", "TRANSFER"),
		"bad frequency":     salary(w, "frequency", "DAILY"),
		"day 32":            salary(w, "dayOfMonth", 32),
		"end before start":  salary(w, "endDate", "2026-11-01"),
		"bad date":          salary(w, "startDate", "tomorrow"),
		"unknown field":     salary(w, "autoPost", true),
		"too many decimals": salary(w, "amount", "1.123456789"),
	} {
		assert.Equal(t, http.StatusBadRequest, post(body).Status, name)
	}
	assert.Equal(t, http.StatusNotFound, post(salary(w, "walletId", "00000000-0000-0000-0000-000000000001")).Status, "unknown wallet")
	res := post(salary(w, "categoryId", w.cat["Transport"]))
	require.Equal(t, http.StatusUnprocessableEntity, res.Status, "an expense category on an income plan")
	assert.Equal(t, "CATEGORY_TYPE_MISMATCH", errCode(t, res))

	t.Run("monthly defaults its day to the start date; weekly and yearly have none", func(t *testing.T) {
		m := w.plan(salary(w, "dayOfMonth", nil, "startDate", "2026-12-10"))
		assert.Equal(t, 10, *m.DayOfMonth)
		wk := w.plan(salary(w, "frequency", "WEEKLY", "dayOfMonth", 5, "startDate", "2026-12-02"))
		assert.Nil(t, wk.DayOfMonth)
	})

	t.Run("a member of another space cannot see or touch the plan", func(t *testing.T) {
		p := w.plan(salary(w))
		other := s.register("other@example.com")
		osid := spaceIDOf(other)
		assert.Equal(t, http.StatusNotFound, s.Get(planURL(osid, "/", p.ID), bearer(other.AccessToken)).Status)
		assert.Equal(t, http.StatusUnauthorized, s.Get(planURL(w.sid)).Status)
	})
}
