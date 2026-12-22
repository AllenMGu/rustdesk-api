package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// The live check is intentionally not cached: a successful directory check
// is required for each new authenticated API request. The worker also checks
// idle sessions; its interval is not a bound on the duration of a full sweep.
const ldapSessionSweepInterval = time.Minute

// Limit directory traffic from authenticated requests as well as the sweep.
// Saturation denies the request rather than accepting stale authorization.
var ldapSessionChecks = make(chan struct{}, 8)

func (us *UserService) sessionAccountAllowed(user *model.User) bool {
	if user == nil || user.Id == 0 {
		return false
	}
	var directory *LdapService
	if AllService != nil {
		directory = AllService.LdapService
	}
	emergencyAccount := user.IsEmergencyAdmin ||
		(directory != nil && directory.Enabled() && emergencyLocalAdminUsernameInConfig(directory.currentConfig(), user.Username))
	if !us.CheckUserEnable(user) {
		if emergencyAccount {
			us.revokeEmergencyAdminSessions(user)
		}
		return false
	}
	if emergencyAccount {
		allowed := user.AuthSource == model.AuthSourceLocal &&
			user.IsAdmin != nil && *user.IsAdmin
		// When LDAP is enabled, the account must still be explicitly allowlisted
		// and the break-glass master switch must remain enabled. When LDAP is
		// disabled, local authentication is the configured normal auth mode.
		if directory != nil && directory.Enabled() {
			allowed = allowed && user.IsEmergencyAdmin && directory.EmergencyLocalAdminAllowed(user.Username)
		}
		if !allowed {
			us.revokeEmergencyAdminSessions(user)
			return false
		}
		return true
	}
	switch user.AuthSource {
	case model.AuthSourceLocal, model.AuthSourceOAuth:
		return true
	case "":
		// Legacy accounts cannot safely be classified by a missing password,
		// matching email address, or an LDAP lookup that returns no result.
		// Require an authoritative LDAP login when directory auth is enabled.
		return directory == nil || !directory.Enabled()
	case model.AuthSourceLDAP:
		if directory == nil {
			return false
		}
		return directory.checkSessionAccount(user)
	default:
		return false
	}
}

func (us *UserService) revokeEmergencyAdminSessions(user *model.User) {
	if err := us.FlushToken(user); err != nil && Logger != nil {
		Logger.WithError(err).Warn("failed to revoke invalid emergency administrator sessions")
	}
}

func (ls *LdapService) checkSessionAccount(user *model.User) bool {
	select {
	case ldapSessionChecks <- struct{}{}:
		defer func() { <-ldapSessionChecks }()
	default:
		return false
	}
	cfg := ls.currentConfig()
	if !cfg.Enable {
		return false
	}
	remote, err := ls.getUserInfoByUsername(cfg, user.Username)
	if err == nil && (remote == nil || !strings.EqualFold(remote.Username, user.Username)) {
		err = ErrLdapUserNotFound
	}
	admin := false
	if err == nil {
		admin, err = ls.authorizeLDAPUser(cfg, remote)
	}
	// A transient lookup error also denies access, but does not destroy every
	// session during a directory outage. Definitive denial and role changes
	// revoke all sessions, and require a fresh login.
	denied := errors.Is(err, ErrLdapUserNotFound) ||
		errors.Is(err, ErrLdapUserDisabled) ||
		errors.Is(err, ErrLdapUserNotAllowed)
	// The administrator role was granted by an LDAP admin group that is no
	// longer configured; the directory cannot re-verify it. Fail closed instead
	// of keeping an unverifiable administrator session alive.
	if !denied && err == nil && user.LdapAdminManaged &&
		strings.TrimSpace(cfg.User.AdminGroup) == "" &&
		user.IsAdmin != nil && *user.IsAdmin {
		denied = true
	}
	// Issue #30 re-review 3d77c1f8 #25: role management is driven solely by the
	// admin-group configuration, matching the mapping path in ldap.go (finding
	// 25). Coupling it to the profile-sync switch made every locally-promoted
	// LDAP administrator look "role-changed" whenever Sync was on and no admin
	// group was configured — the directory reports non-admin, which mismatched
	// the local role, revoked the session and rejected login. The fail-closed
	// case (directory authority removed) is handled separately by the
	// LdapAdminManaged check above and is unaffected.
	managedRole := strings.TrimSpace(cfg.User.AdminGroup) != ""
	roleChanged := err == nil && managedRole && (user.IsAdmin == nil || *user.IsAdmin != admin)
	if denied || roleChanged {
		if deleteErr := (&UserService{}).FlushToken(user); deleteErr != nil && Logger != nil {
			Logger.WithError(deleteErr).Warn("LDAP session revocation failed; access denied")
		}
		return false
	}
	if err != nil {
		return false
	}
	// Do not accept a check that raced a settings change or account edit.
	// Comparing the immutable config snapshots also covers live rollback.
	if !reflect.DeepEqual(ls.currentConfig(), cfg) {
		return false
	}
	var current model.User
	if err := DB.First(&current, user.Id).Error; err != nil ||
		current.AuthSource != model.AuthSourceLDAP ||
		current.Username != user.Username ||
		current.Status != model.COMMON_STATUS_ENABLE ||
		current.IsAdmin == nil || user.IsAdmin == nil ||
		*current.IsAdmin != *user.IsAdmin {
		return false
	}
	*user = current
	return true
}

// RunSessionReconciliation checks LDAP accounts that still have unexpired
// sessions, including idle clients. It is started after migration by the
// server command, not by service construction or password-reset commands.
func (ls *LdapService) RunSessionReconciliation(ctx context.Context) {
	ticker := time.NewTicker(ldapSessionSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ls.reconcileSessions(ctx)
		}
	}
}

func (ls *LdapService) reconcileSessions(ctx context.Context) {
	var lastID uint
	for ctx.Err() == nil {
		var users []model.User
		live := DB.Model(&model.UserToken{}).Select("1").
			Where("user_tokens.user_id = users.id AND user_tokens.expired_at > ?", time.Now().Unix())
		err := DB.WithContext(ctx).Where("users.id > ? AND auth_source = ?", lastID, model.AuthSourceLDAP).
			Where("EXISTS (?)", live).Order("users.id ASC").Limit(100).Find(&users).Error
		if err != nil {
			if Logger != nil {
				Logger.WithError(err).Warn("LDAP session reconciliation query failed")
			}
			break
		}
		for i := range users {
			if ctx.Err() != nil {
				return
			}
			if users[i].Status != model.COMMON_STATUS_ENABLE {
				if err := (&UserService{}).FlushToken(&users[i]); err != nil && Logger != nil {
					Logger.WithError(err).Warn("Disabled account session revocation failed")
				}
			} else {
				ls.checkSessionAccount(&users[i])
			}
			lastID = users[i].Id
		}
		if len(users) < 100 {
			break
		}
	}
	if ctx.Err() == nil {
		ls.reconcileEmergencySessions(ctx)
	}
}

// reconcileEmergencySessions proactively invalidates idle sessions for
// persistently marked break-glass accounts after their allowlist, role, or
// master switch is revoked.
func (ls *LdapService) reconcileEmergencySessions(ctx context.Context) {
	var lastID uint
	for ctx.Err() == nil {
		var users []model.User
		live := DB.Model(&model.UserToken{}).Select("1").
			Where("user_tokens.user_id = users.id AND user_tokens.expired_at > ?", time.Now().Unix())
		err := DB.WithContext(ctx).Where("users.id > ? AND is_emergency_admin = ?", lastID, true).
			Where("EXISTS (?)", live).Order("users.id ASC").Limit(100).Find(&users).Error
		if err != nil {
			if Logger != nil {
				Logger.WithError(err).Warn("emergency administrator session reconciliation query failed")
			}
			return
		}
		us := &UserService{}
		for i := range users {
			if ctx.Err() != nil {
				return
			}
			us.sessionAccountAllowed(&users[i])
			lastID = users[i].Id
		}
		if len(users) < 100 {
			return
		}
	}
}
