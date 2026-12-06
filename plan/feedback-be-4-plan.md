# Feedback round 4: backend plan (percentage-split shared wallets, investment accounts)

Nov 28, 2026 · @jo

Scope: backend only (Go, chi, sqlc, goose, Postgres). Nothing here is implemented yet. Paths are relative to `/home/jonathanr/code/hzzt-all/hzzt`. API base is `/api/v1`. Error envelope is `httpx.ErrorEnvelope` with `apperror` codes (see `plan/plan.md` Appendix B). This follows `plan/feedback-be-3-plan.md`. It does not replace it. The frontend counterpart is `../hzzt-fe/plan/feedback-fe-10-plan.md`.

## 0. The two requests

1. **A wallet shared with another person at a percentage**, where every transaction on that wallet (income, expense, transfer, and a BUY that funds an investment from the wallet) is attributed between the owner and the participant(s) by that percentage. This is new — nothing in `plan/plan.md` covers it. `wallets` today belong to a **Space** (`internal/wallets`, migration `00007`), and a Space already has joint members (`space_members`, migration `00003`), but a Space has no percentages: every member sees the whole wallet, not a personal share of it.
2. **An investment broker/exchange shared with another person.** This already exists as a fully specified, not-yet-built phase: **P18, "Investment accounts (securities & exchanges)"** (`plan/plan.md` lines ~978-1013), status **Backlog** in the phase tracker. It groups investments under a `SECURITIES` or `EXCHANGE` account and reuses the P14 shared-investment model (owner + percentage participants) at the account level. Section 2 below turns that existing spec into an execution plan; the data model and API are copied from `plan/plan.md` almost unchanged, since nothing there needs to change for this round.

Both features reuse the pattern already built and shipped in **P14 (shared investments, `internal/investments/shares.go`)**: an owner, 1-10 participants with `share_bps` (1-10,000, must sum to 10,000), email-invite or name-only participants, an audit trail (`*_share_changes`), and `allocation.Split` / `allocation.SplitPct` (`internal/platform/allocation`) for the actual percentage math. Reusing that pattern instead of inventing a new one is the main design decision in this document.

## 1. Phase P20: Shared wallets with percentage splits

**Goal:** A wallet can be co-owned by up to 10 people, each with a percentage share. Every transaction that touches the wallet's balance — income, expense, adjustment, a transfer out, or an investment BUY funded from it — is split between the participants by their current share for reporting and net-worth purposes, the same way P14 splits an investment's value, cost basis and P/L.

**Depends on:** P7 (wallets/ledger), P9 (transfers), P13 (investment buy/sell through wallets), P14 (the pattern this reuses). **Size:** Medium-Large. Proposed insertion: after P18, before Hardening (Hardening moves from P19 to P21, the same renumbering P18 already did to P19 once).

**What does not change:** `internal/ledger` stays the only writer of `wallets.balance`, and keeps summing the *whole* transaction against the *whole* wallet, exactly as today. A shared wallet still has one real balance. Percentage sharing is an **attribution layer on top** — "of this ₹500 expense, 300 is Alice's and 200 is Bob's" — not a change to how the wallet's own balance is computed. This mirrors P14, where an investment still has one quantity and one avg price; sharing only splits how the value is *counted* per person.

### 1.1 Data model

- `wallets.is_shared boolean not null default false` — maintained by the handler, same as `investments.is_shared`.
- `wallet_participants` (mirrors `investment_participants`, migration `00010`):
  `id, wallet_id (FK wallets, cascade), role (OWNER|PARTICIPANT), user_id (nullable FK users), display_name (1-60 chars), email (citext, nullable), share_bps (1-10000), status (ACTIVE|INVITED|DECLINED|REMOVED), attached_space_id (nullable FK spaces), invited_at, responded_at`.
  Same indexes as `investment_participants`: unique `(wallet_id, user_id)` where `user_id is not null`; partial index on `(wallet_id)` where `status <> 'REMOVED'`; email lookup index where `status = 'INVITED'`.
- `wallet_share_changes` (mirrors `investment_share_changes`): `id, wallet_id, changed_by_id, before jsonb, after jsonb, created_at (clock_timestamp())`.
- No new column on `transactions`. A split is **computed on read** from the wallet's *current* `wallet_participants`, never stored per transaction. This is a deliberate limitation carried over from P14 (see `plan/plan.md` risk R-04: "percentages fixed while contributions vary over time; v1 uses explicit percentages only") — changing a wallet's shares changes how its *past* transactions are attributed too, same as changing an investment's shares today changes its past valuation. Flag this to the user explicitly; it is the same trade-off they already accepted for P14, but worth confirming it is still acceptable for a spending wallet (where past months are more likely to be looked back on than past investment valuations are).

### 1.2 Split rules

- `allocation.Split(amount, shares []int, minorUnits)` (`internal/platform/allocation/allocation.go:20`, already built for P14/P15) splits one signed amount by `share_bps` using the largest-remainder method, so the parts always add up to the whole to the currency's minor unit. Reused as-is for every transaction amount.
- Applies to every transaction whose `wallet_id` **or** `to_wallet_id` is the shared wallet: `INCOME`, `EXPENSE`, `ADJUSTMENT`, `OPENING_BALANCE` split the single `amount`; `TRANSFER` (including a wallet-to-wallet transfer and an investment BUY/SELL, which are `TRANSFER` rows per `ledger.go`) splits whichever side (`amount` for the source wallet, `to_amount` for the destination) belongs to the shared wallet. No new case in `ledger.Deltas` — that function keeps producing one delta per wallet; the split is computed alongside it, from the same transaction row, by a new function in `internal/wallets` (not `internal/ledger`, to keep ledger's job exactly "balance effects" and not grow it into "attribution effects").
- A participant's "my share" of the wallet balance uses the same `ownershipFactor` idea as P14's net worth: the owner's space counts `owner_bps / 10000` of the wallet's balance and of every transaction on it; a participant's attached space counts `participant_bps / 10000`. No double counting — this is exactly P14 section "Net worth" (`plan/plan.md` line 847), applied to a wallet instead of an investment.

### 1.3 Who can transact

**Decision, proposed default:** sharing a wallet changes only how it is *counted*, not who may *spend from it*. Creating, editing or deleting a transaction on the wallet stays gated by today's rule — the caller must be a member of the wallet's own Space (`SpaceMemberMiddleware`), unchanged. A participant's acceptance only attaches the wallet's **read-only, my-share figures** into one of their own spaces (`GET .../wallets?include=shared`, same shape as P14's `include=shared`), exactly like a shared-in investment. This is simpler and safer than also granting a participant write access into a Space they are not a member of, and it matches the one pattern already in the codebase. If the user instead wants participants to be able to spend from the wallet directly (e.g. a shared household wallet where both partners swipe the same card), that is a **different, larger feature** — it would mean a transaction can belong to a Space the actor is not a member of, which doesn't exist anywhere today — and should be scoped as its own phase after this one ships, not folded in here.

### 1.4 API (mirrors P14's shape exactly)

| Method | Path | Notes |
|---|---|---|
| GET | `/spaces/{spaceId}/wallets/{id}/participants` | owner |
| PUT | `/spaces/{spaceId}/wallets/{id}/participants` | owner; full replacement `[{participantId?, email?, displayName, sharePct}]`; sum must be exactly 100.00% (422 `SHARE_TOTAL_INVALID`); owner included with share > 0; max 10 (422 `PARTICIPANT_LIMIT`) |
| DELETE | `/spaces/{spaceId}/wallets/{id}/participants` | owner; stop sharing, 100% back to owner |
| GET | `/me/shared-wallet-invitations` | invitee inbox |
| POST | `/me/shared-wallet-invitations/{participantId}/accept` | invitee; `{spaceId}` (must be a member of that space) |
| POST | `/me/shared-wallet-invitations/{participantId}/decline` | invitee |
| POST | `/me/shared-wallets/{participantId}/leave` | participant; share stays allocated, becomes name-only, owner notified via audit |
| GET | `/spaces/{spaceId}/wallets?include=shared` | extends P7's wallet list: shared-in items flagged `ownership: "SHARED_IN"`, read-only, `myShareBps`, balance for my share and the total |
| GET | `/spaces/{spaceId}/transactions/{id}` and the list endpoint | gains `splits: [{participantId, displayName, shareBps, amount}]` when `wallet_id` (or `to_wallet_id`) is a shared wallet, computed at read time, not stored |

### 1.5 Tasks

| ID | Task | Technical approach | Pri | Size |
|---|---|---|---|---|
| P20-T01 | Migration + sqlc | `wallets.is_shared`, `wallet_participants`, `wallet_share_changes`, same shape as `00010` | Critical | S |
| P20-T02 | Port the P14 participant service | New `internal/wallets/shares.go`, adapted line-for-line from `internal/investments/shares.go` (`Participants`, `SetParticipants`, `planParticipants`, `StopSharing`, `Invitations`, `AcceptInvitation`, `DeclineInvitation`, `LeaveSharedWallet`, `auditParticipant`, `ShareChanges`) — same validation (sum 10000 bps, owner present, max 10, email masking for non-owners) | Critical | M |
| P20-T03 | Transaction split helper | `wallets.Split(t sqlc.Transaction, participants []sqlc.WalletParticipant) []Split`, called from the transaction list/detail handlers when the wallet `is_shared`; covers `INCOME`/`EXPENSE`/`ADJUSTMENT`/`OPENING_BALANCE` (split `amount`) and `TRANSFER` (split whichever of `amount`/`to_amount` is this wallet's side), including a `TRANSFER` row with `investment_action = BUY` | Critical | M |
| P20-T04 | Wallet list + shared-in listing | `include=shared` on `GET /spaces/{spaceId}/wallets`, `myShareBps`, my-share balance, total balance; read-only guard — any write to a shared-in wallet from the participant's own space → 404 | Critical | M |
| P20-T05 | Net worth / dashboard integration | `networth.Compute` and the dashboard aggregator use `ownershipFactor` per space for a shared wallet's balance, same mechanism as P14 — no double counting between the owner's space and an accepted participant's space | Critical | M |
| P20-T06 | Tests | Unit: `allocation.Split` reused correctly for negative (expense) and positive (income) amounts; a 3-way split always sums back to the transaction amount; a BUY transaction splits correctly. E2E: invite/accept/decline/leave; 99.99% sum → 422; non-owner PUT → 403; non-member of either space → 404; net worth split across owner + participant spaces | Critical | M |

### 1.6 Open decisions (proposed defaults, confirm before implementation)

1. Who may spend from a shared wallet — **proposed: only members of the wallet's own Space, unchanged from today** (section 1.3). Confirm this is enough, versus wanting participants to transact directly.
2. Shares are **current, not historical** — changing them changes the attribution of past transactions too, same limitation as P14. Confirm this is acceptable for a spending wallet.
3. Max participants per wallet — proposed 10, matching P14 and P18.
4. A wallet with `account_id` is out of scope here — wallets and investment accounts (P18) are separate hierarchies; this phase does not need P18 to ship first, or vice versa.

**Acceptance criteria:** a wallet split 70/30 between owner and a participant shows a ₹1,000 expense as ₹700/₹300 in each side's transaction list and in each side's net worth, the owner's own space only counts 70% of the wallet's balance, the participant's attached space counts 30%, a BUY funded from that wallet splits the same way, a non-member gets 404, and the percentage total is enforced at exactly 100.00%.

---

## 2. Phase P18: Investment accounts (securities & exchanges) — execution plan

This phase is **already fully specified** in `plan/plan.md` (§8, "P18: Investment accounts") and needs no redesign — it is copied here only so this round has one place that answers "what about a shared broker/exchange", and to sequence it against P20 above. Status in the tracker is **Backlog**; everything else (P0-P17) is **Done**.

**Goal:** Group investments under a wrapper — a *securities* account for stocks (a brokerage) or an *exchange* account for crypto — so one wrapper holds many instruments, shows combined totals, and can be **shared as a whole** at a percentage, reusing the P14 participant model keyed by account instead of by investment.

**Data model** (`plan/plan.md`, unchanged):
- `investment_accounts`: `id, space_id, name, kind (SECURITIES|EXCHANGE), is_shared, archived_at, created_at, updated_at`; unique `(space_id, lower(name))`.
- `investments.account_id` nullable FK. Kind rule: `SECURITIES` holds `ID_STOCK`/`US_STOCK`; `EXCHANGE` holds `CRYPTO`. Existing investments stay ungrouped until assigned.
- Sharing reuses the P14 tables, keyed by account: `investment_account_participants`, `investment_account_share_changes` — same shape as `investment_participants`/`investment_share_changes`, same rules (owner present, sum 10,000 bps, owner-only writes, audit rows, invitations).

**API** (`plan/plan.md`, unchanged):

| Method | Path | Notes |
|---|---|---|
| POST / GET | `/spaces/{spaceId}/investment-accounts` | create; list with value, cost, unrealized/realized P/L, holdings count (converted, my-share) |
| GET / PATCH / DELETE | `/spaces/{spaceId}/investment-accounts/{id}` | DELETE only when empty (409 `ACCOUNT_NOT_EMPTY`); otherwise archive |
| PUT / DELETE | `/spaces/{spaceId}/investment-accounts/{id}/participants` | as P14 |
| GET/POST | invitation inbox, accept, decline, leave | as P14, for accounts |
| POST/PATCH | `/spaces/{spaceId}/investments` | accepts optional `accountId`; kind mismatch → 422 `ACCOUNT_KIND_MISMATCH` |
| GET | `/spaces/{spaceId}/investments?accountId=` | filter; `accountId=none` for ungrouped |

**Tasks** (`plan/plan.md` P18-T01 to T07, unchanged — reproduced for this round's tracking):

| ID | Task | Pri | Size |
|---|---|---|---|
| P18-T01 | Migration + sqlc queries | Critical | S |
| P18-T02 | Account CRUD + kind validation (`internal/investmentaccounts`) | Critical | M |
| P18-T03 | Assign/move investments; block moving an investment with its own participants into a shared account (409 `INVESTMENT_HAS_PARTICIPANTS`) | Critical | M |
| P18-T04 | Account valuation: sum holdings with P10's `Value`/`Summarize` | Critical | M |
| P18-T05 | Account-level sharing: reuse `allocation.Split` + the P14 flow keyed by account; holdings inherit the account's shares | Critical | L |
| P18-T06 | Net worth / allocation integration, no double counting | Critical | M |
| P18-T07 | Tests: kind rules, totals, move in/out, shared account visible to a participant, non-member 404, ledger invariant unaffected | Critical | M |

**Sequencing with P20:** independent — P18 shares an *investment account*, P20 shares a *wallet*. Both copy the same P14 pattern but key it on a different entity, so they can be built in either order or in parallel. Build P18 first only because it was already scoped before this round; nothing blocks doing P20 first if that is the more urgent request.

**Acceptance criteria** (`plan/plan.md`, unchanged): a crypto account holding BTC and ETH reports their combined value and P/L; adding a stock to it → 422; sharing an account 50/50 gives the participant 50% of every holding (including ones added later) in their net worth and allocation; individual investment sharing still works; a non-member gets 404.
