# Feedback round: backend plan

Scope: backend only (Go, chi, sqlc, goose, Postgres). Nothing here is implemented yet. Paths are relative to `/home/jonathanr/code/hzzt`. API base is `/api/v1`. Error envelope is `httpx.ErrorEnvelope` with `apperror` codes (see `plan/plan.md` Appendix B).

## 0. Summary of findings

| # | Item | Finding |
|---|---|---|
| 1 | Grouping by exchange/broker | Not modelled. The data exists only as free text in `investments.details` JSONB (`exchangeOrWallet` for CRYPTO, `broker` for ID_STOCK, `platform` for US_STOCK/GLOBAL_ETF; `internal/investments/types.go:92-125`, `inputs.go:56-78`). `GET /spaces/{id}/investments` returns a flat list plus one portfolio `summary` (`handlers.go:220`, `valuation.go:177-212`). |
| 2 | "Percentage per exchange/broker" | No such field exists. The only percentage in the investments domain is `investment_participants.share_bps` (co-ownership, `00010_shared_investments.sql`). Confirmed: a new per-wrapper percentage, edited one wrapper at a time. See section 2. |
| 3 | Shared user gets "investment not found" | Root cause confirmed, section 3. |
| 4 | Asset page data, 2dp, wallet prefs | No single summary endpoint. Wallet list has no per-wallet base value or percent. Decimals are serialised at full DB precision (target: IDR/JPY 0 decimals, others 2). |
| 5 | Share flow redirect | No server-side redirect exists; small response changes remove the reasons the client redirects (section 5). |

## 1. Investments grouped by category then wrapper

### Current state
- `ListWith` (`internal/investments/service.go:112-195`) returns `Items` plus `Summary`. Grouping is absent and `details` is untyped for grouping purposes.
- Wrapper name is free text, not normalised: "Binance" and "binance " would be two groups.
- Shared-in items (`Ownership=SHARED_IN`) belong to the owner's space and carry the owner's `details`; they must be grouped using the same keys.

### Design decision
Add a first-class, indexed wrapper column instead of grouping on JSONB at read time.

- Migration `00014_investment_wrapper.sql`:
  - `ALTER TABLE investments ADD COLUMN wrapper text CHECK (wrapper IS NULL OR char_length(wrapper) BETWEEN 1 AND 60);`
  - Backfill: `UPDATE investments SET wrapper = NULLIF(btrim(COALESCE(details->>'exchangeOrWallet', details->>'broker', details->>'platform')), '')` (US_STOCK/GLOBAL_ETF: prefer `platform`, since `exchange` there is the listing venue such as NASDAQ, not the broker).
  - `CREATE INDEX investments_space_wrapper_idx ON investments (space_id, asset_type, lower(wrapper)) WHERE deleted_at IS NULL;`
  - Down: drop index and column.
- Keep `details.*` as is for backward compatibility; the service writes `wrapper` from the input on create/update (derive from the same detail field if the client does not send `wrapper`). Add optional top-level `wrapper` to create/patch inputs (`inputs.go`, `CreateRequestDoc` in `handlers.go:236`).
- Grouping key: `lower(btrim(wrapper))`, display label = most recent casing. Null wrapper groups under `"Unassigned"` (`wrapper: null` in JSON).
- sqlc: update `CreateInvestment`, `UpdateInvestment`, `UpdateInvestmentPosition` (position update must not clear it) and `sharedInRow` (`service.go:198`, add `Wrapper`) in `internal/db/queries/investments.sql`, `shares.sql`; run `sqlc generate`.

### New endpoint

`GET /spaces/{spaceId}/investments/grouped?include=shared`

Reuses `ListWith` output so valuations, FX, shared allocation and warnings stay identical to the flat list. Grouping is done in a new `internal/investments/grouping.go` (pure function, unit-testable).

```json
{
  "currency": "IDR",
  "total": { "value": "1500000.00", "cost": "1200000.00", "unrealizedPl": "300000.00", "unrealizedPlPct": "25.00" },
  "categories": [
    {
      "assetType": "CRYPTO",
      "label": "Crypto",
      "value": "900000.00", "cost": "700000.00", "unrealizedPl": "200000.00", "unrealizedPlPct": "28.57",
      "pctOfTotal": "60.00",
      "wrappers": [
        {
          "wrapper": "Binance", "key": "binance",
          "value": "600000.00", "cost": "450000.00", "unrealizedPl": "150000.00", "unrealizedPlPct": "33.33",
          "pctOfCategory": "66.67", "pctOfTotal": "40.00",
          "targetPct": "60.00",
          "count": 3,
          "items": [ { "...": "InvestmentDTO, unchanged shape" } ]
        }
      ]
    }
  ],
  "warnings": []
}
```

- Sums use base-currency figures only (`valuation.base`); items without FX are excluded and reported in `warnings`, same rule as `Summarize` (`valuation.go:189`).
- Percentages: `pctOfCategory`, `pctOfTotal` are `null` when the denominator is 0. Pie data is therefore directly `wrappers[].value` / `pctOfCategory`.
- The category-level pie data is `categories[].pctOfTotal`.
- `items` may be dropped via `?items=false` for lightweight chart-only use.
- Errors: 400 `VALIDATION_FAILED` (bad `include`), 404 space not found (existing middleware).

Keep `GET /investments` as is (non-breaking). Also add `wrapper` to `InvestmentDTO`.

## 2. Editing the percentage per exchange/broker (wrapper level)

### Decision (confirmed by the user)
The percentage belongs to the **wrapper**, edited one wrapper at a time. It is not stored per investment and there is no bulk update of the investments inside a wrapper. Current code has no such field: the only percentage is `investment_participants.share_bps` (co-owner split, unrelated).

### Model
- Migration `00015_wrapper_allocations.sql`:
  ```sql
  CREATE TABLE investment_wrapper_allocations (
      id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
      space_id      uuid NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
      asset_type    text NOT NULL CHECK (asset_type IN ('CRYPTO','ID_STOCK','US_STOCK','MUTUAL_FUND','GLOBAL_ETF')),
      wrapper_key   text NOT NULL CHECK (char_length(wrapper_key) BETWEEN 1 AND 60),  -- lower(btrim(wrapper))
      label         text NOT NULL CHECK (char_length(label) BETWEEN 1 AND 60),
      pct_bps       integer NOT NULL CHECK (pct_bps BETWEEN 0 AND 10000),
      updated_by_id uuid NOT NULL REFERENCES users (id),
      updated_at    timestamptz NOT NULL DEFAULT now(),
      UNIQUE (space_id, asset_type, wrapper_key)
  );
  ```
  Basis points, same convention as `share_bps` / `bpsPct` (`shares.go:379`).
- sqlc `internal/db/queries/wrapper_allocations.sql`: `ListWrapperAllocations(space_id)`, `GetWrapperAllocation`, `UpsertWrapperAllocation`, `SumWrapperAllocations(space_id, asset_type, exclude_key)` (locks the category rows `FOR UPDATE` inside the tx), `DeleteWrapperAllocation`.

### Sum-to-100 rule: "allow remainder, cap at 100"
A single-wrapper edit cannot satisfy "exactly 100" without touching the others, so:
- The sum of all explicitly set percentages in a category must be **<= 100.00**. Exceeding returns 422 `ALLOCATION_EXCEEDS_100` (new code, add to Appendix B; the error `details` carry `{ "assigned": "70.00", "available": "30.00" }`).
- The unassigned remainder (100 minus assigned) is reported as `unallocatedPct` per category and is not forced onto any wrapper. A category may be left below 100 until the user finishes editing.
- Wrappers with no row have `targetPct: null` (unset), not 0.
- The check runs in a transaction that locks the category's rows to avoid two concurrent edits both passing.
- The response always includes the category's resulting total and remainder so the FE can show "30% left to assign".

### Endpoints
`PATCH /spaces/{spaceId}/investments/wrappers/{assetType}/{wrapperKey}` (wrapperKey is the lowercased wrapper, URL-encoded; `_unassigned` is rejected)
```json
{ "targetPct": "40.00" }
```
200 response:
```json
{ "assetType": "CRYPTO", "wrapper": "Binance", "targetPct": "40.00", "actualPct": "33.33",
  "category": { "assignedPct": "70.00", "unallocatedPct": "30.00" } }
```
`targetPct: null` clears the wrapper's percentage (the row is deleted); 204 is not used so the FE gets the new remainder.
`GET /spaces/{spaceId}/investments/wrappers` returns all wrappers with `targetPct`, `actualPct`, `driftPct` and per-category `assignedPct`/`unallocatedPct`. (`grouped`, section 1, embeds the same fields.)

Validation and errors:
- `targetPct`: decimal, at most 2 places, 0 to 100 (reuse `shareBps`, `shares.go:144`): 400 `VALIDATION_FAILED` otherwise.
- `assetType` validated with `MetaFor`: 400; unknown wrapper (no live investment in that category and no existing row): 404 `WRAPPER_NOT_FOUND` (new code).
- Sum above 100: 422 `ALLOCATION_EXCEEDS_100`.
- Permissions: any space member (OWNER or MEMBER) may edit; targets are space-level planning data, not co-owned money. A shared-in viewer only reaches their own space, so they never edit the owner's targets. Every write sets `updated_by_id`.
- Renaming a wrapper (changing `investment.wrapper` text) leaves the old row orphaned; the service moves/merges the row when the last investment of the old key changes (or lists orphaned rows with `actualPct: "0.00"`). Decide in implementation; tested either way.

### Tests
Unit: sum-cap math, bps conversion. E2E: set 60 then 50 on a second wrapper returns 422 with `available`; set, update (sum recalculated excluding self), clear to null; remainder returned; unknown wrapper 404; non-member 404; two concurrent PATCHes cannot exceed 100.

## 3. Bug: shared user gets "investment not found"

### Root cause
Lookups are keyed by the path space, but a shared-in investment lives in the owner's space, not the participant's.

- `ListWith` lists shared-in items via `ListSharedInInvestments`, whose `i.space_id <> p.attached_space_id` (`internal/db/queries/shares.sql`, "ListSharedInInvestments"). The FE therefore opens `/spaces/{participantAttachedSpaceId}/investments/{id}` for that item.
- `Service.Get` calls `GetInvestment(ID, SpaceID=path space)` (`internal/investments/service.go:251`, query `investments.sql` `GetInvestment ... WHERE id=$1 AND space_id=$2`). The row's `space_id` is the owner's space, so `pgx.ErrNoRows` becomes `errInvestmentNF` (`types.go:46`, `INVESTMENT_NOT_FOUND`, 404).
- Same flaw in every per-item route called from the detail page: `RefreshPrice` (`service.go:454`), `Update` (`service.go:484`, `GetInvestmentForUpdate`), trades (`trade.go:207`, `trade.go:419`), `Participants` (`shares.go:170`), `ShareChanges` (`shares.go:562`), `lockInvestment` for sharing. Write paths should still reject (owner-only), but with 403 `OWNER_ONLY`, not 404.
- Also `item()` (`service.go:268-295`) values only from the owner's point of view (`shareOf(... Role == RoleOwner)`, `views(..., inv.CreatedByID, ...)`) and builds the conversion context from `inv.SpaceID`, so even a successful lookup would show the owner's share and owner's base currency to the participant.

Name-only participants and `INVITED` rows are intentionally not users, so they do not need access; `DECLINED`/`REMOVED`/left rows must lose access.

### Fix
1. New query `GetInvestmentForViewer(id, space_id, user_id)` in `investments.sql`: return the investment when `space_id = $2` (owned) **or** an `investment_participants` row exists with `investment_id = id`, `status = 'ACTIVE'`, `user_id = $3`, `role = 'PARTICIPANT'`, `attached_space_id = $2`. (Keep `GetInvestment` for owner-only writes.)
2. `Service.Get(ctx, space, viewer, id)`:
   - Resolve via the new query; compute `Ownership` (`OWNER` or `SHARED_IN`).
   - For `SHARED_IN`: build `cc` from the **viewer's attached space** (`BuildContext(spaceID)`), the viewer's `Share` (`mine = p.ID == myParticipantID`), `views(rows, viewer, false)` (masked emails), `MyShareBps`, `TotalValuation`, `Realized` allocated for the viewer. Refactor so `ListWith` and `Get` share one `valueForViewer` helper to avoid divergence.
3. Write routes (`Update`, `Delete`, `RefreshPrice`, trades, participants, share-changes): when the investment is found through the participant path, return 403 `OWNER_ONLY` instead of 404. Implement by a small `loadForWrite` helper: first owner lookup; on miss, check participant lookup; if found, `ownerOnlyError()`; else `errInvestmentNF`. No existence leak: non-participants still get 404.
4. Transactions list for a shared-in investment (`/transactions?investmentId=`) stays owner-space only; out of scope (note in Q4).
5. Swagger: add `403 OWNER_ONLY` on the write routes and a description on `get` of the shared-in behaviour. Regenerate `docs/`.

### Tests
- `test/e2e/sharing_test.go` additions (helpers `sharedList`, `spaceIDOf` exist):
  - bob (ACTIVE participant, attached space) `GET /spaces/{bobSpace}/investments/{id}` returns 200, `ownership=SHARED_IN`, `valuation` equals bob's share, `totalValuation` equals the whole, owner email masked, base currency is bob's space currency.
  - Same call with the owner's space id as bob returns 404 (not a member of it).
  - carol (INVITED, not accepted), declined, removed and left participants get 404.
  - bob `PATCH`, `DELETE`, `POST refresh-price`, `POST trades` on the shared-in item return 403 `OWNER_ONLY`; `GET participants` returns 403.
  - Random uuid returns 404; non-member of space returns 404.
  - Bob attached to space A cannot open via his other space B (404).
- Unit: `valueForViewer` with owner vs participant share; sums of all participants' base values equal total (existing `allocation` guarantee).

## 4. Supporting data for the FE

### 4.1 Asset page summary
Existing endpoints, and why they are not enough:
- `GET /investments` gives per-investment balance/PnL but no category roll-up (fixed by section 1).
- `GET /wallets` returns native balances and one total; `AggregateResult.Breakdown` is per currency, not per wallet (`internal/currency/convert.go:105-131`), so no wallet percentages.
- `GET /manual-assets?kind=` returns items and `totals` per kind. The user confirmed there is no sub-category: the "category" of fixed assets, money owed and debt is the existing `kind`, so no schema change.
- `GET /networth` (networth.go) gives only the section totals.

Add one aggregate endpoint rather than five FE calls:

`GET /spaces/{spaceId}/assets/summary` (new package `internal/assets` or in `networth`; reuse `networth.Service.Compute`'s conversion context so all numbers use one FX snapshot)

```json
{
  "currency": "IDR", "asOf": "...",
  "netWorth": "0.00",
  "cash":        { "total": "0.00", "pctOfNetWorth": "0.00", "wallets": [ { "id", "name", "type", "currency", "balance", "baseBalance", "pctOfTotal" } ] },
  "investments": { "total": "0.00", "cost": "0.00", "unrealizedPl": "0.00", "unrealizedPlPct": "0.00",
                   "categories": [ { "assetType", "label", "value", "unrealizedPl", "unrealizedPlPct", "pctOfTotal" } ] },
  "fixedAssets": { "total": "0.00", "items": [ { "id","name","currency","value","baseValue","pctOfTotal" } ] },
  "receivables": { "...": "same shape" },
  "liabilities": { "...": "same shape" },
  "warnings": []
}
```
Honours `trackingMode` (CASH_ONLY returns only `cash`), like `Compute`. Errors: 404 space. Tests: `test/e2e/networth_test.go` additions: sums equal `/networth`, CASH_ONLY, missing FX rate yields `warnings` and exclusion.

### 4.2 Pie chart data (percent of total)
- Wallets: extend `WalletDTO` (`wallets/handlers.go:60-90`) in the list response only with `baseBalance` and `pctOfTotal` (computed in `wallets.Service.List` using the same `currency.Aggregate` loop; extend `Aggregate`/`BreakdownEntry` to also return per-label base amounts, or convert per wallet via `currency.Convert`). `null` when FX is missing.
- Investments: `pctOfTotal` per investment in the list response (`valuation.base.marketValue` over `summary.totalValue`), plus `pctOfCategory`/`pctOfTotal` per wrapper from section 1. Percent allocation uses largest-remainder (`allocation.Split` at 2 places on bps) so slices add to exactly 100.00.

### 4.3 Decimal cap (confirmed: IDR and JPY 0 decimals, others max 2)
Findings: `shopspring/decimal` marshals as full-precision quoted strings (e.g. `"12.34567891"`). Money fields come straight from `numeric(28,8)`; `unrealizedPlPct` is unrounded division (`valuation.go:206`). `money.RoundToMinor` / `MinorUnits` exist (`platform/money/money.go:35-50`) but are not applied on output, and `MinorUnits` currently also maps KRW, VND, CLP etc. to 0 and BHD/KWD/JOD/OMR/TND to 3.

Rule:
- Money amounts in a currency: IDR and JPY serialise with **0 decimals** (`"150000"`); every other currency with **at most 2** (`"12.50"`, fixed 2 places). Add `money.DisplayDecimals(currency)` returning 0 for IDR/JPY and 2 otherwise (it intentionally ignores the 3-decimal and KRW/VND entries in `minorUnits`; leave `MinorUnits` untouched because ledger and allocation rely on it; Q1 asks whether KRW/VND should also be 0).
- Percentages (`unrealizedPlPct`, `pctOfTotal`, `pctOfCategory`, `targetPct`, `actualPct`, `sharePct`): always 2 decimals, currency independent.
- Implementation: type `money.Amount{ D decimal.Decimal; Cur string }` with `MarshalJSON` rounding half away from zero to `DisplayDecimals(Cur)`, and `money.Pct` rounding to 2. Aggregates use the base currency; native fields use the investment/wallet currency.
- Apply to presentation-only fields: `Valuation.{MarketValue, CostBasis, UnrealizedPL}` (quote currency), `BaseValues.*` and `Summary.*` (base currency), `RealizedPLDTO`, `WalletDTO.{Balance, Reserved, Available}`, `AggregateResult.Total`, `BreakdownEntry`, networth `Summary`, dashboard and manual-asset values, new `baseBalance` fields.
- Do not cap inputs or stored precision, nor price-like and quantity fields (`quantity`, `avgBuyPrice`, `manualPrice`, `price`, `fxRate`, `fees`): crypto needs up to 18 places and the FE re-sends what it read on edit.
- Round only at serialisation; totals sum unrounded values. For pie percentages use `allocation.Split` on the percent scale so slices add to exactly 100.00.
- Tests: table tests for rounding (IDR, JPY, USD, negatives, half cases); e2e assertion that IDR/JPY money strings match `^-?\d+$`, other currencies `^-?\d+\.\d{2}$`, percentages `^-?\d+\.\d{2}$`.

### 4.4 Per-wallet display preferences (hide logo/name/type): synced, server-side
Confirmed: must sync across devices. Today `user_preferences` holds only user-level globals (`00004_user_preferences.sql`, `users/preferences.go`), and `wallets.card_style` is space-shared, so per-viewer flags must not go there.

- Migration `00016_user_wallet_prefs.sql`:
  ```sql
  CREATE TABLE user_wallet_prefs (
      user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
      wallet_id  uuid NOT NULL REFERENCES wallets (id) ON DELETE CASCADE,
      hide_logo  boolean NOT NULL DEFAULT false,
      hide_name  boolean NOT NULL DEFAULT false,
      hide_type  boolean NOT NULL DEFAULT false,
      updated_at timestamptz NOT NULL DEFAULT now(),
      PRIMARY KEY (user_id, wallet_id)
  );
  ```
- sqlc `internal/db/queries/wallet_prefs.sql`: `GetWalletPref`, `UpsertWalletPref`, `DeleteWalletPref`.
- Endpoints (inside the space group so membership is enforced; `wallets` package):
  - `PUT /spaces/{spaceId}/wallets/{id}/display-prefs` body `{ "hideLogo": true, "hideName": false, "hideType": false }`, returns 200 with the same object; an all-false body deletes the row. 404 `WALLET_NOT_FOUND` for a wallet not in the space.
  - `PATCH` variant with optional fields is acceptable; pick PATCH to match `updateRequest` style.
  - Embed `displayPrefs` in `WalletDTO` for the calling user in `GET /wallets` and `GET /wallets/{id}` (LEFT JOIN on `user_id`), so no extra request. Defaults all false.
- Privacy: prefs are per user; other members never see them.
- Tests: set and read back; second member of the space sees defaults; deleting the wallet cascades; non-member 404; wallet of another space 404.

## 5. Share-investment flow (Investments page): redirect findings

Checked the whole backend: there is **no server-side redirect or navigation hint** in the share flow. The only `http.Redirect` is the docs route (`internal/server/router.go:56`). So the redirect after sharing is client behaviour.

Likely reason the client redirects away (backend-related): after the owner shares, the investment becomes `isShared=true`, and the responses give the client little to update in place:
- `PUT .../participants` returns only `ParticipantsResponse` (`handlers.go:479-520`), not the updated investment; `DELETE .../participants` returns 204 (`handlers.go:524`). The client must refetch `GET /investments/{id}` to refresh `isShared`, `participants`, `myShareBps` and the shared valuation.
- For a participant, opening the item fails with 404 today (bug 3), which makes a post-share or post-accept navigation to the investment look broken, and a redirect away is the easy workaround. Fixing bug 3 removes this cause.
- `POST /me/shared-investment-invitations/{id}/accept` returns 204 (`handlers.go:642`) with no ids, so the client cannot deep link to the accepted investment.

Planned (small, backward compatible) changes:
1. `PUT .../participants` response adds `investment` (full `InvestmentDTO`, fresh `isShared`, `participants`, valuations) next to `items`.
2. `DELETE .../participants` keeps 204 (stop sharing); the client refetches, or supports `?return=investment` returning 200 with the `InvestmentDTO`.
3. Accept returns `200 { "spaceId", "investmentId" }` instead of 204 (the FE currently ignores the body).
4. Depends on Phase A so the shared-in detail page can open.
Tests: e2e asserts the new response bodies; participant can open the returned `investmentId` in the returned `spaceId`.

## 6. Tasks (phased)

**Progress** (ticked when the phase's branch passes lint/tests and is pushed with a PR):
- [x] Phase A: shared-investment fix
- [x] Phase B: wrapper grouping
- [x] Phase C: allocation editing
- [x] Phase D: asset summary and decimals
- [x] Phase E: wallet prefs and share flow

**Phase A: bug fix (ship first).** Section 3.
- Tasks: `GetInvestmentForViewer` query; `valueForViewer` refactor; `loadForWrite` helper; swagger; e2e tests.
- Acceptance: all section 3 tests pass; existing `sharing_test.go` still green; `make lint test test-e2e`.

**Phase B: wrapper grouping and percent output.** Sections 1, 4.2.
- Tasks: migration 00014 + backfill; sqlc regenerate; create/patch accept `wrapper`; `grouping.go` + unit tests; `GET /investments/grouped`; `pctOfTotal` on wallets and investments.
- Acceptance: category and wrapper sums equal `summary` to the cent; null-wrapper group; shared-in items grouped; case-insensitive wrapper merge; FX-missing items in `warnings`.

**Phase C: allocation editing.** Section 2.
- Tasks: migration 00015; queries; single-wrapper `PATCH .../investments/wrappers/{assetType}/{wrapperKey}` and `GET .../wrappers`; `ALLOCATION_EXCEEDS_100`, `WRAPPER_NOT_FOUND`; swagger and Appendix B update.
- Acceptance: sum above 100 returns 422 with `available`; remainder reported; clear via null; 2dp enforced; non-member 404; concurrent edits safe.

**Phase D: asset summary and decimals.** Sections 4.1, 4.3.
- Tasks: `money.Amount`/`money.Pct` (IDR/JPY 0 decimals, others 2); apply across DTOs; `GET /assets/summary`; wallet per-wallet base values.
- Acceptance: regex check on outputs; summary totals equal `/networth`; one FX snapshot per response.

**Phase E.** Section 4.4 synced wallet display prefs (migration 00016, PATCH endpoint, `displayPrefs` in wallet DTO); section 5 share-flow response changes.

## 7. Open questions

- Q1: Should KRW, VND and other currencies already at 0 minor units in `money.minorUnits`, and 3-decimal ones (KWD etc.), also display with 0 / 2 decimals? The plan assumes only IDR and JPY are 0 and everything else is 2.
- Q2: May a wrapper percentage be set for a wrapper with no investments yet (planned future allocation)? The plan currently answers 404 `WRAPPER_NOT_FOUND`.
- Q3: Wrapper normalisation: only case and whitespace (planned), or alias merging? Optional autocomplete endpoint for existing wrappers.
- Q4: Should a shared-in participant see the investment's transactions and realized P/L history, or only valuation and their share?

Resolved by the user: percentage is per wrapper and edited singly (section 2); no sub-category for fixed assets, money owed or debt (4.1); wallet display prefs are synced (4.4); IDR/JPY 0 decimals, others max 2 (4.3); redirect is client-side (5).
