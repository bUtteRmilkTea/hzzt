# Plan: monthly net-worth recap, fixed-asset transactions, manual mutual-fund PnL

Dec 6, 2026. Covers backend (`hzzt`) and frontend (`hzzt-fe`).

## Decisions (confirmed with user)

| Feature | Decision |
| --- | --- |
| Net-worth recap | Month-end table plus per-component breakdown. No contributions-vs-market split, no manual backfill (v1). |
| Fixed-asset transaction | BUY / SELL **without** a wallet. No cash movement. |
| Mutual-fund PnL | User types **total PnL** (amount) as of a date. NAV entry stays supported. |

## What already exists (do not rebuild)

- `net_worth_snapshots`: one row per space per UTC day (cash, investments, fixed_assets, receivables, liabilities, net_worth, currency). Written by the 00:15 UTC cron in `internal/networth/history.go`.
- `GET /spaces/{id}/net-worth/history?range=` returns points plus a live point for today. FE: `features/growth/GrowthChart.tsx`.
- `manual_assets` (kind `FIXED_ASSET`) has `current_value` and `manual_asset_value_changes` (reason MANUAL/SETTLEMENT). No cost basis, no transactions.
- `investment_valuations` stores a typed NAV per `as_of`, with a snapshot of quantity and cost_basis. Value = quantity × nav. PnL is derived. Endpoints: `GET/POST /investments/{id}/valuations`, `DELETE .../{valuationId}`. Owner-only, MUTUAL_FUND only.

## 1. Monthly net-worth recap

### Backend
- New `GET /spaces/{spaceId}/net-worth/recap?months=12` (default 12, max 60).
- For each calendar month (UTC) with data: take the **last snapshot of the month**. The current month uses the live point and is flagged `live: true`.
- Response per month: `month` (YYYY-MM), `asOf` (the date used), `netWorth`, `changeAmount`, `changePct` vs the previous listed month (null for the first, or when the previous is 0), and the components `cash`, `investments`, `fixedAssets`, `receivables`, `liabilities`.
- Reuse the base-currency rule from `History`: skip snapshots in another currency. Return `currency` and `coverage` (first month with data), so the UI can say "history starts Mar 2026".
- Add a query `ListMonthEndSnapshots` (`DISTINCT ON (date_trunc('month', date)) … ORDER BY month, date DESC`) in `queries/dashboard.sql`, then `sqlc generate`.
- Code goes in `internal/networth/recap.go` plus a handler in `handlers.go`. Update the swagger annotations and `docs/`.
- Tests: `recap_test.go` (unit: month picking, change math, currency skip, empty and single month) and `test/e2e/networth_recap_test.go`.
- No migration needed.

### Frontend
- `shared/api/networth.ts`: `useNetWorthRecap(spaceId, months)`, plus a query key and invalidation alongside the other net-worth keys.
- New `features/growth/RecapTable.tsx` (or a "Monthly" tab beside the chart): newest-first rows with month, net worth, ± amount and %, and an expandable row for the component breakdown. Use the existing money formatting, hidden-amounts (reveal) behavior and green/red delta styles.
- Empty state for a new space ("Recap appears after the first month-end snapshot").
- Tests: unit for row mapping, plus a component test with MSW (`test/msw/`).

## 2. Fixed-asset transactions (BUY / SELL, no wallet)

### Behavior (assumptions to confirm at review)
- `manual_assets` gains `cost_basis numeric(28,8)` (nullable; null = unknown, backfilled from `current_value` at migration so existing assets start at PnL 0).
- **BUY** `{date, amount, note}`: `cost_basis += amount`, `current_value += amount`.
- **SELL** `{date, valueSold, proceeds, note}`: `valueSold` is how much of the current value leaves (a full sale = current value). Cost removed = `cost_basis × valueSold / current_value`. Realized gain = `proceeds − cost removed`. `current_value -= valueSold`. Reject `valueSold > current_value`.
- Each transaction also writes a `manual_asset_value_changes` row (new reason `TRANSACTION`) so the existing history and revert UI stay consistent. The change row links to the transaction.
- Deleting a transaction reverses its effect (only if it is the latest, or if later transactions stay valid, same rule as `DeleteTrade`).
- Only `FIXED_ASSET` supports this. Others return 422 `TRANSACTION_NOT_SUPPORTED`.
- Net-worth effect: the value changes, no wallet. The existing contribution math will count it as market change. Fine for v1 because the contributions split is out of scope.

### Backend
- Migration `00033_fixed_asset_transactions.sql`:
  - `manual_assets.cost_basis`.
  - Table `manual_asset_transactions` (`id`, `asset_id`, `kind` BUY/SELL, `occurred_on` date, `amount`, `value_sold` null for BUY, `cost_removed` null for BUY, `realized_gain` null for BUY, `note`, `created_by_id`, `created_at`).
  - Extend the reason CHECK on value changes with `TRANSACTION`, plus a nullable `asset_transaction_id`.
- Service (`internal/manualassets/transactions.go`): `AddTransaction`, `ListTransactions`, `DeleteTransaction`, all under the row lock used by `Update`.
- Routes under the existing asset prefix: `GET/POST /assets/{id}/transactions`, `DELETE /assets/{id}/transactions/{txnId}`.
- Asset DTO adds `costBasis`, `unrealizedGain` (`current_value − cost_basis`), `realizedGain` (sum).
- `Update` must stop silently overwriting `current_value` in a way that breaks cost basis: a manual revalue changes value only, not cost basis.
- Tests: unit for BUY/SELL math (partial, full, over-sale, zero value), and e2e for the full flow, delete/revert, and the non-fixed-asset 422.

### Frontend
- `AssetDetailScreen`: for FIXED_ASSET show cost basis, unrealized gain, realized gain, and a Transactions list beside the existing history.
- New `AssetTransactionSheet.tsx` (BUY/SELL toggle, date, amount, value sold and proceeds for SELL, note), modeled on `SettleSheet.tsx` and `TradeSheet.tsx`. Add `features/assets/transactions.ts` for form validation and money parsing, hooks in `hooks.ts`, and invalidate asset, asset-summary and net-worth keys on success.
- Regenerate `shared/api/schema.d.ts` from the new swagger.
- Tests: form unit tests, a sheet test with MSW, and a Playwright spec in `test/e2e`.

## 3. Mutual-fund PnL entered by hand

### Approach
Reuse `investment_valuations` so everything downstream (investment value, net worth, valuation history) keeps working.
- `POST /investments/{id}/valuations` accepts **either** `nav` **or** `pnl` (exactly one, else 422).
- With `pnl`: server computes `value = cost_basis + pnl` and `nav = value / quantity`. Reject `quantity = 0` with 422 `PNL_NEEDS_POSITION`, and reject `value < 0`.
- Store `value` exactly as `cost_basis + pnl`. `nav` is derived and rounded to 8 decimals, so `quantity × nav` can differ from `value` by a negligible amount. Flag this in the code comment.
- New column `entry_mode text NOT NULL DEFAULT 'NAV' CHECK (IN ('NAV','PNL'))` and nullable `pnl_input numeric(28,8)` so the UI can show what the user typed. Row DTO adds `entryMode`.
- A later BUY/SELL does not rewrite old entries (already guaranteed by the stored quantity and cost snapshot).

### Backend
- Migration `00032_valuation_pnl_entry.sql` for the two columns.
- Update the add-valuation input parsing in `internal/investments/valuations.go`, the swagger docs, and sqlc queries and models.
- Tests: extend `valuations_test.go` (pnl→nav math, negative PnL, quantity 0, both or neither field) and e2e `valuations_test.go` (a PnL entry changes the investment value and the net worth).

### Frontend
- `ManualPriceSheet.tsx`: add a segmented toggle "NAV | Total PnL". In PnL mode, input a signed amount, show a live preview of the resulting value and PnL%, and validate with the existing money helpers (`features/investments/valuation.ts`).
- Valuation history rows show "PnL entered: +Rp x" when `entryMode = PNL`.
- Tests: sheet unit test (mode switch, sign, preview) and extend `priceSource.test.tsx`.

## Order of work

1. **Recap** (BE then FE). It has no migration and no dependencies, so it is the fastest win.
2. **MF PnL** (BE then FE). Small and self-contained.
3. **Fixed-asset transactions** (BE then FE). Largest, with the most open rules.
4. Regenerate the OpenAPI schema for the FE after each BE step. Each step ships behind its own PR.

## Risks and notes

- `hzzt-fe` has uncommitted WIP and about 31 known failing tests in WIP areas. Never stash or reset. Compare test results against that baseline.
- The recap depends on snapshot history. Spaces older than the cron have gaps, and the UI must say where coverage starts.
- Fixed-asset BUY/SELL without a wallet means cash is not reconciled. That is intentional for v1. A later "link to wallet" option would reuse the settlement pattern.

## Open questions

1. Fixed-asset SELL: is `valueSold` + `proceeds` right for partial sales, or should v1 allow only full sales?
2. Should existing fixed assets start with cost basis = current value (PnL 0), or be left unknown until the user sets it?
3. Should the recap include a "this month so far" live row? The plan says yes.

## Status (Dec 6, 2026): all three built, tested, not committed

Deviations from the plan above:

- **Recap**: month grouping is done in Go over `ListNetWorthSnapshots`; no new SQL query.
- **MF PnL**: the frontend had no valuations UI at all, so it was built new: `ValuationSheet` (Total PnL | NAV, Profit/Loss switch, preview), `ValuationHistory`, and a "Record value" button on mutual-fund detail. Migration is `00032_valuation_pnl_entry.sql`.
- **Fixed-asset transactions** (migration `00033_fixed_asset_transactions.sql`):
  - Net-worth contributions already treated a fixed asset's first value row as a purchase and its deletion as a disposal. BUY/SELL now feed the same flow (`ListFixedAssetFlows`: BUY adds the amount, SELL removes `valueSold`), so they are NOT market change. This corrects the "counts as market change" note in the fixed-asset section.
  - Delete rule: only the transaction behind the asset's newest value change can be deleted (409 `VALUE_CHANGED_SINCE` otherwise). A TRANSACTION history entry cannot be reverted directly (409 `USE_TRANSACTION_DELETE`).
  - `cost_basis` is NOT NULL DEFAULT 0; existing fixed assets were backfilled to `current_value`, and new fixed assets start at cost = value. Other kinds keep 0 and the API omits the gain fields for them.
  - A sale for 0 (a gift) is allowed. A sale of the full value takes all the cost (no rounding drift).
