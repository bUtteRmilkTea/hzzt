## [feat]: authentication (P2)

Implements Phase P2 of `plan/plan.md`: email/password auth with JWT access tokens and rotating refresh tokens.

> Note: this branch is stacked on `feat/project-foundation` (P1), which has not been merged to `development`, so the diff includes the P1 commits. The P2 work is the last 11 commits.

### Endpoints (`/api/v1/auth`)

| Method | Path | Auth | Notes |
|---|---|---|---|
| POST | `/register` | public | 201, sets `rt` cookie, emits `user.registered` |
| POST | `/login` | public | generic `INVALID_CREDENTIALS`, with timing-safe dummy hash for unknown emails |
| POST | `/refresh` | cookie | rotates the refresh token |
| POST | `/logout` | cookie | revokes the token family, clears the cookie |
| POST | `/logout-all` | bearer | revokes all of the user's tokens |
| POST | `/change-password` | bearer | revokes other sessions, keeps the current one |
| POST | `/forgot-password` | public | always 200, identical for known and unknown emails |
| POST | `/reset-password` | public | single use, 30 min expiry, revokes all sessions |
| GET | `/me` | bearer | current user |

### Implementation

- **Migration `00002_auth.sql`:** `users`, `refresh_tokens` and `password_reset_tokens`. Email is `citext`, unique among live (non-deleted) users only. Indexes are on `refresh_tokens(user_id)` and `(family_id)`.
- **Passwords:** argon2id, 8–128 characters, rejected if equal to the email.
- **Tokens:** HS256 access JWT (`sub`, `fam`, 15m). Refresh and reset tokens are 32 random bytes, and only their sha256 hash is stored.
- **Reuse detection:** presenting an already-rotated refresh token revokes the whole family and returns `REFRESH_TOKEN_REUSED`. The revocation is committed even though the request errors.
- **Cookie:** `rt` is httpOnly, `SameSite=Lax`, `Path=/api/v1/auth`, and `Secure` in production.
- **Rate limits:** login 5/min per IP+email, register 5/min per IP, forgot-password 3/15min per IP.
- **Middleware:** `auth.Service.Middleware` verifies the bearer token, rejects soft-deleted users and puts the user in context.
- **Infra added (not in P1):**
  - `platform/events`: synchronous in-process event bus.
  - `platform/email`: console, in-memory and Resend drivers.
  - `httpx.RateLimiter`: in-memory fixed-window limiter.
  - `db.WithTx`: transaction helper that is safe to nest.
- **Config and sqlc:** new optional `EMAIL_FROM`. `users.password_hash` is tagged `json:"-"` in sqlc output.

### Deviations from the plan

- `AuthMiddleware` is applied per route group rather than via a global `auth.Public()` tag. Chi runs route-level middleware after global ones, so a tag can't opt a route out.
- The Resend driver calls the HTTP API directly instead of using the SDK.
- New error code `INVALID_CURRENT_PASSWORD` (422) for a wrong current password on change-password. It's added to Appendix B.
- No cross-space isolation tests yet, since spaces arrive in P3.
- Go stays at 1.23.4. `golang.org/x/time` is pinned to v0.9.0 because newer versions require Go 1.26.

### Testing

- `make lint`: 0 issues.
- `make test` and `make test-e2e`: all pass.
- Unit tests cover JWT issue, parse and rejection (expired, wrong secret, tampered, `alg=none`), the password policy, the event bus and the rate limiter.
- E2E tests cover every endpoint (happy path, validation, unauthenticated). They also cover reuse detection, expired refresh and reset tokens, reset-token single use and invalidation, soft-deleted users, hash-only storage, the cookie attributes and the rate limits.
- Smoke test: started the API and ran register, `/auth/me`, refresh and forgot-password. `/api/docs` is served.

### Follow-ups

- **P3:** subscribe to `user.registered` to create the default space, and add the `last_active_space_id` FK.
- **P5:** decide between Frankfurter (plan D-03) and freecurrencyapi. A `FREECURRENCY_API_KEY` is in local `.env` only.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
