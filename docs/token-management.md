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