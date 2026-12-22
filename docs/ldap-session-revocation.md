# LDAP session revocation and emergency administrator isolation (database version 273)

## Upgrade

Back up the database and configuration, and schedule a maintenance window. Version 270 adds the internal `users.auth_source` field; version 272 adds the independent `emergency_auth_audits` table and the persistent `users.is_emergency_admin` marker, and invalidates all existing database sessions once more (there is no version 271); version 273 adds the `users.ldap_admin_managed` role-origin marker and backfills it for existing LDAP-managed administrators. All clients must sign in again after this upgrade. All existing database sessions are revoked once, in the migration transaction, because old records have no trustworthy authentication-source metadata.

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
- When the LDAP admin group is removed from the configuration, accounts whose administrator role was granted by that group (the persistent `ldap_admin_managed` marker) can no longer be verified against the directory: their sessions are revoked and fresh logins are denied until the operator reconfigures the admin group or demotes the account through the application. Administrators whose role was granted locally are unaffected.
- Directory outages or group lookup errors deny the request but do not delete every session solely because of a transient outage. Revalidation is also performed on login.
- A worker begins a scan of LDAP-managed and persistently marked emergency-administrator accounts with unexpired sessions every minute, including idle clients. It revokes idle emergency sessions after the allowlist, master switch, account status, or administrator role is withdrawn. This is a sweep cadence, not a guaranteed completion bound; directory latency, account count and the bounded concurrency budget affect sweep time.
- Requests started after the directory reflects a revocation must pass a fresh check; in-flight requests are not retroactively interrupted. Configure the enabled attribute correctly for the directory (AD: `userAccountControl`).
- An independent hbbs instance that only validates a signed JWT cannot observe database token deletion. Its revocation delay can be as long as the remaining signed JWT lifetime; already established remote connections are not forcibly interrupted by this API change. Do not treat the API checks as an end-to-end remote-control revocation guarantee. The hbbs/JWT integration and token lifetime policy need separate validation under finding 16.
- OAuth auto-linking is now bounded (finding 04): only provider-verified emails can auto-link an existing account, and administrator or directory-managed accounts are never auto-linked (an explicit authenticated bind is required); the userinfo subject must match the verified ID token subject. The trustworthiness of pre-existing OAuth identity links and the full OIDC state machine remain separate findings.

## Emergency local administrator (finding 03)

Emergency local fallback is disabled by default. To authorize a dedicated account, configure the deployment-owned allowlist in `conf/config.yaml`:

```yaml
ldap:
  emergency-local-admin: true
  emergency-local-admin-users:
    - breakglass-admin
```

The allowlist is deliberately excluded from the web LDAP settings API. Only explicitly listed usernames can enter the emergency path, and the local database account must be enabled, marked `AuthSource=local`, have `IsAdmin=true`, and have a configured local password. Create the dedicated local account before adding its name to the allowlist. Once reserved, the name cannot be reused by local account creation or OAuth registration/binding; existing OAuth links to a reserved emergency account are not accepted for login. Reserve these names exclusively for local emergency accounts; the same usernames must not exist in AD/OpenLDAP. If a directory object with a reserved name is found, LDAP authentication is rejected and local fallback is not attempted.

Fallback is allowed only when the directory user is not found or the LDAP user search/service bind is unavailable. A known LDAP user's invalid password, disabled status, group denial, or permission/profile synchronization failure never falls back to local authentication. If LDAP is disabled by an operator, normal local authentication behavior applies to local accounts; this is a separate maintenance mode, not the break-glass path.

Successful allowlisted attempts and denied fallback attempts by allowlisted or existing local-administrator accounts are written to the separate `emergency_auth_audits` table with username, local user ID when known, client IP/type/platform, outcome and a fixed reason code. Passwords and password hashes are never recorded. A successful emergency login is denied if the audit insert fails. The table is read-only through the application API; administrators can query it at `GET /api/admin/emergency_auth_audit/list` (admin privilege required).

Example reason codes include `ldap_unavailable`, `ldap_user_not_found`, `directory_name_conflict`, `local_password_rejected`, and `emergency_fallback_disabled`, `emergency_marker_sync_failed`, and `not_allowlisted`. At API startup, every existing database account named in the allowlist is permanently marked as an emergency account. The marker is not cleared when a username is later removed from the allowlist. With LDAP enabled, removing the name or disabling the master switch causes existing sessions to be rejected and flushed on their next use. The application also prevents emergency accounts from being renamed or deleted, and prevents OAuth login/binding even after the allowlist entry is removed. When LDAP is explicitly disabled, the system returns to its normal local-authentication mode. The allowlist is deployment-owned; changes require reloading/restarting the API process.

## LDAP settings recovery (finding 08)

The web-saved LDAP settings live in an encrypted file (`data/ldap-settings.json` by default) protected by `RUSTDESK_API_SETTINGS_KEY`. A first start without that file is normal and uses `conf/config.yaml`/environment values. If a saved file exists but cannot be loaded or decrypted (corruption, wrong/missing key, tampering), the service enters an explicit safe recovery state instead of silently downgrading authentication to the baseline:

- `Authenticate`, directory lookups, email mapping, and the configuration test fail closed with `LdapSettingsRecoveryRequired`; the settings document reports `recovery_active` and `load_error`.
- Emergency local fallback does NOT activate: unreadable settings are not a directory outage, and the denial is audited with reason `ldap_settings_recovery`.
- Saving and rollback stay blocked while the file is unreadable, so recoverable data is never overwritten.
- Recovery procedure: restore the original `RUSTDESK_API_SETTINGS_KEY` (or repair the file) and restart; if the saved configuration is lost, move the settings file aside and save a fresh configuration through the admin API. Note that while recovery is active, the baseline `conf/config.yaml` still governs whether directory authentication is attempted at all — deployments that rely on web-saved LDAP settings should monitor the ERROR-level recovery log at startup.

## Rollback

Restore the pre-upgrade database backup and application version together if required. Old code does not enforce the new source marker; an application-only downgrade removes the new authorization checks. Existing clients should reauthenticate after recovery.
