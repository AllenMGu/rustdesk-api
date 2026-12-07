# LDAP session revocation (database version 270)

## Upgrade

Back up the database and configuration, and schedule a maintenance window. Version 270 adds the internal `users.auth_source` field. All existing database sessions are revoked once, in the migration transaction, because old records have no trustworthy authentication-source metadata. Clients must sign in again.

A successful LDAP account mapping marks that account as LDAP-managed. New local and independently registered OAuth accounts receive their respective source. Historical unclassified accounts cannot obtain or use API sessions while LDAP is enabled. Do not infer their origin from a blank password or a directory lookup returning no match.

For an independently verified non-LDAP historical account, the server operator can run the following commands against the same database/configuration, with the API stopped:

```sh
apimain --config ./conf/config.yaml classify-legacy-account USER_ID local
apimain --config ./conf/config.yaml classify-legacy-account USER_ID oauth
```

Only classify accounts after verifying their original identity and authorization. This command accepts only previously unclassified accounts, requires a local password or OAuth binding as applicable, and revokes their database sessions. Never classify a directory-managed account as local/OAuth. Plan recovery of a verified local emergency account before enabling the upgraded API. LDAP-managed accounts cannot use local password fallback, even when LDAP is subsequently disabled.

## Authorization behavior

- Desktop and administrative API token validation and session issuance check directory-managed accounts against current directory status and allowed/admin group policy. The check uses no cached positive authorization result.
- Directory deletion, disabled account, removal from allowed groups, or a managed admin-role mismatch revokes existing API sessions. A changed role requires reauthentication. Local account disablement is never automatically reversed by directory profile sync.
- Directory outages or group lookup errors deny the request but do not delete every session solely because of a transient outage. Revalidation is also performed on login.
- A worker begins a scan of LDAP accounts with unexpired sessions every minute, including idle clients. This is a sweep cadence, not a guaranteed completion bound; directory latency, account count and the bounded concurrency budget affect sweep time.
- Requests started after the directory reflects a revocation must pass a fresh check; in-flight requests are not retroactively interrupted. Configure the enabled attribute correctly for the directory (AD: `userAccountControl`).
- An independent hbbs instance that only validates a signed JWT cannot observe database token deletion. Its revocation delay can be as long as the remaining signed JWT lifetime; already established remote connections are not forcibly interrupted by this API change. Do not treat the API checks as an end-to-end remote-control revocation guarantee. The hbbs/JWT integration and token lifetime policy need separate validation under finding 16.
- OAuth identity linking and dedicated emergency account isolation remain findings 04 and 03; these changes do not establish the trustworthiness of an existing OAuth identity link.

## Rollback

Restore the pre-upgrade database backup and application version together if required. Old code does not enforce the new source marker; an application-only downgrade removes the new authorization checks. Existing clients should reauthenticate after recovery.
