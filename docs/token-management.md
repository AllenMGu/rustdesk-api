# Session credential management (Issue #30 finding 06)

## Current state after remediation

- The admin session list (`GET /api/admin/user_token/list`) returns `model.UserTokenDTO`: every session row is projected through `model.NewUserTokenDTO`, and the `token` field contains only `model.MaskToken(token)` (`****` plus the last four characters). The full credential is never serialized by management APIs.
- Login responses still return the token that was just issued to the calling client; that is the credential's intended delivery channel, not a leak.
- Regression test: `TestTokenListMasksSessionCredentials` (service package) asserts the masked projection and that the serialized list never contains the full credential.

## Evaluation: digest storage and lookup

Storing a digest instead of the plaintext token would protect sessions against database disclosure (a stolen backup or SQL injection readout would no longer yield usable credentials). Assessment:

**Recommended change (follow-up, not included in this PR):**

1. Keep `user_tokens.token` as the storage column but store `hex(sha256(token))`.
2. `GenerateToken` keeps returning the plaintext token to the client and persists only the digest.
3. Every lookup path (`InfoByAccessToken`, `GetUuidByToken`, and any raw `token = ?` query) hashes the incoming credential before querying. Centralizing these lookups behind one helper avoids misses.
4. Migration (new database version): convert existing plaintext rows in place. SQLite/MySQL/PostgreSQL differ in available hash functions, so the conversion must run in Go: stream rows, compute `sha256` per row, and update. The conversion is one-way; operators must back up before upgrading, and all clients must re-authenticate because plaintext tokens stop validating.
5. The JWT path (`VerifyJWT`) is unaffected: JWTs are self-contained and stateless with respect to this column.

**Risks and costs:**

- One-way migration: a rollback to the previous version cannot recover plaintext tokens; the documented recovery is "clients re-authenticate".
- Every session check performs one extra SHA-256 (negligible) but lookup queries must be audited to ensure none still compares plaintext.
- Digest lookup is equality-only; any future "list tokens by value" admin feature would need the digest form.

**Why deferred:** the masking DTO removes the API-level exposure that finding 06 targets. Digest storage is a defense-in-depth measure with a one-way migration and broad lookup-path changes, so it should ship as its own reviewed change with a dedicated migration test rather than riding along with this finding.
## Session lifecycle consistency (Issue #30 finding 16)

The JWT signature expiry and the database session expiry are now driven by
a single source of truth, `Config.SessionExpiry()`:

- `app.token-expire` governs **both** the `user_tokens.expired_at` session
  expiry and the JWT `exp` claim set at signing time.
- `jwt.expire-duration` is retained only as a legacy fallback for
  configurations that set it alone; when both keys are set to different
  values, startup logs a warning and `app.token-expire` wins.
- With neither set, the historical seven-day default applies.

Refresh, logout, and revocation semantics:

- **Refresh** (`RefreshAccessToken`) extends the database session but caps
  it at the JWT signature's fixed `exp` (the signature cannot be re-issued
  without a new token). The database therefore never reports a session as
  alive while the signature already rejects the same token. Opaque tokens
  (no JWT key configured) have no signature bound and keep the full sliding
  window.
- **Logout / admin revocation** delete the database row; the API rejects
  the session immediately even though the JWT remains cryptographically
  valid until `exp` (stateless tokens cannot be recalled). Revocation is
  therefore effective at the API boundary, not at the signature.
- **hbbs verification**: hbbs validates tokens with the shared key and the
  `exp` claim only — it cannot consult the database. The JWT `exp` is the
  authoritative upper bound there, and API-side revocation does **not**
  propagate to hbbs. For immediate relay-side revocation, rotate the JWT
  key (all sessions must re-authenticate) or stop the relay service.
