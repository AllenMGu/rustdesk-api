package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/utils"
)

var ErrLdapEmergencyAccountReserved = errors.New("LDAP username is reserved for a local emergency administrator")
var ErrLdapUserAmbiguous = errors.New("LDAP user lookup returned multiple entries")
var ErrEmergencyAdminOAuthBinding = errors.New("OAuth binding is forbidden for a local emergency administrator")

const (
	emergencyAuthOutcomeSuccess = "success"
	emergencyAuthOutcomeDenied  = "denied"
)

type EmergencyAuthMetadata struct {
	ClientIP string
	Client   string
	Platform string
}

// SyncEmergencyAdminAccounts permanently marks any existing account whose
// username is deployment-reserved. The marker survives allowlist removal so
// already-issued sessions can be revoked and the account cannot be repurposed.
func SyncEmergencyAdminAccounts() error {
	if AllService == nil || AllService.LdapService == nil {
		return nil
	}
	if DB == nil || !DB.Migrator().HasColumn(&model.User{}, "is_emergency_admin") {
		return errors.New("database migration 272 is required before starting the API")
	}
	if !DB.Migrator().HasTable(&model.EmergencyAuthAudit{}) {
		return errors.New("emergency authentication audit table is missing; database migration 272 is required")
	}
	for _, configured := range AllService.LdapService.currentConfig().EmergencyLocalAdminUsers {
		username := normalizeEmergencyUsername(configured)
		if username == "" {
			continue
		}
		var count int64
		if err := DB.Model(&model.User{}).Where("LOWER(username) = ?", username).Count(&count).Error; err != nil {
			return fmt.Errorf("find emergency administrator %q: %w", username, err)
		}
		if count == 0 {
			if Logger != nil {
				Logger.WithField("username", username).Warn("configured emergency administrator account was not found; create it before enabling break-glass login")
			}
			continue
		}
		if err := DB.Model(&model.User{}).Where("LOWER(username) = ?", username).
			UpdateColumn("is_emergency_admin", true).Error; err != nil {
			return fmt.Errorf("mark emergency administrator %q: %w", username, err)
		}
	}
	return nil
}

func (us *UserService) authenticateLocalPassword(username, password string) *model.User {
	u := &model.User{}
	if err := DB.Where("username = ?", username).First(u).Error; err != nil || u.Id == 0 || u.AuthSource == model.AuthSourceLDAP {
		return &model.User{}
	}
	ok, newHash, err := utils.VerifyPassword(u.Password, password)
	if err != nil || !ok {
		return &model.User{}
	}
	if newHash != "" {
		if err := DB.Model(u).Update("password", newHash).Error; err != nil {
			return &model.User{}
		}
		u.Password = newHash
	}
	return u
}

func emergencyFallbackEligible(err error) bool {
	// A known LDAP account with a bad password, disabled status, denied group
	// membership, or failed permission sync must never fall back to local auth.
	if errors.Is(err, ErrLdapUserNotFound) ||
		errors.Is(err, ErrLdapConnectFailed) ||
		errors.Is(err, ErrLdapBindService) {
		return true
	}
	if !errors.Is(err, ErrLdapSearchFailed) {
		return false
	}
	// A generic search/configuration error is not sufficient evidence that
	// the directory is unavailable. Only transport failures may activate
	// the break-glass path.
	var networkError net.Error
	if errors.As(err, &networkError) || errors.Is(err, io.EOF) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return false
}

func emergencyFallbackReason(err error) string {
	switch {
	case errors.Is(err, ErrLdapSettingsRecoveryRequired):
		// Issue #30 finding 08: unreadable saved settings are not a directory
		// outage; no fallback may activate, the operator must recover the
		// settings file or key.
		return "ldap_settings_recovery"
	case errors.Is(err, ErrLdapEmergencyAccountReserved):
		return "directory_name_conflict"
	case errors.Is(err, ErrLdapUserAmbiguous):
		return "directory_identity_ambiguous"
	case errors.Is(err, ErrLdapPermissionSyncFailed), errors.Is(err, ErrLdapUserSyncFailed):
		return "directory_authorization_error"
	case errors.Is(err, ErrLdapUserDisabled):
		return "directory_account_disabled"
	case errors.Is(err, ErrLdapUserNotAllowed):
		return "directory_group_denied"
	case errors.Is(err, ErrLdapPasswordNotMatch):
		return "directory_password_rejected"
	case errors.Is(err, ErrLdapUserNotFound):
		return "ldap_user_not_found"
	case errors.Is(err, ErrLdapConnectFailed), errors.Is(err, ErrLdapBindService):
		return "ldap_unavailable"
	case errors.Is(err, ErrLdapSearchFailed):
		if emergencyFallbackEligible(err) {
			return "ldap_unavailable"
		}
		return "ldap_search_failed"
	default:
		return "directory_auth_rejected"
	}
}

func (us *UserService) emergencyLocalLogin(username, password string, ldapErr error, meta EmergencyAuthMetadata) *model.User {
	ldapService := AllService.LdapService
	if ldapService == nil {
		return &model.User{}
	}

	username = us.formatUsername(username)
	reservedUsername := ldapService.IsEmergencyLocalAdminUsername(username)
	localAdmin := us.InfoByUsername(username)
	if localAdmin.Id > 0 && reservedUsername && !localAdmin.IsEmergencyAdmin {
		if err := DB.Model(localAdmin).UpdateColumn("is_emergency_admin", true).Error; err != nil {
			if auditErr := us.recordEmergencyAuthAudit(localAdmin, username, meta, emergencyAuthOutcomeDenied, "emergency_marker_sync_failed"); auditErr != nil && Logger != nil {
				Logger.WithError(auditErr).Error("failed to persist emergency marker failure audit")
			}
			return &model.User{}
		}
		localAdmin.IsEmergencyAdmin = true
	}
	if !reservedUsername {
		// Record attempts by existing local administrators that try to use the
		// fallback without being explicitly allowlisted.
		if localAdmin.Id > 0 && localAdmin.AuthSource == model.AuthSourceLocal &&
			localAdmin.IsAdmin != nil && *localAdmin.IsAdmin {
			if err := us.recordEmergencyAuthAudit(localAdmin, username, meta, emergencyAuthOutcomeDenied, "not_allowlisted"); err != nil && Logger != nil {
				Logger.WithError(err).Error("failed to persist non-allowlisted emergency login audit")
			}
		}
		return &model.User{}
	}

	reason := emergencyFallbackReason(ldapErr)
	allowed := ldapService.EmergencyLocalAdminAllowed(username)
	if !allowed {
		reason = "emergency_fallback_disabled"
	} else if !emergencyFallbackEligible(ldapErr) {
		// Do not permit a local password to override an LDAP policy decision.
	} else if localAdmin.Id == 0 {
		reason = "local_account_missing"
	} else if localAdmin.AuthSource != model.AuthSourceLocal {
		reason = "local_account_source_mismatch"
	} else if localAdmin.IsAdmin == nil || !*localAdmin.IsAdmin {
		reason = "local_account_not_admin"
	} else if localAdmin.Status != model.COMMON_STATUS_ENABLE {
		reason = "local_account_disabled"
	} else if strings.TrimSpace(localAdmin.Password) == "" {
		reason = "local_password_not_configured"
	} else {
		ok, newHash, err := utils.VerifyPassword(localAdmin.Password, password)
		if err != nil || !ok {
			reason = "local_password_rejected"
		} else {
			if newHash != "" {
				if err := DB.Model(localAdmin).Update("password", newHash).Error; err != nil {
					reason = "local_password_upgrade_failed"
				} else {
					localAdmin.Password = newHash
				}
			}
			if reason != "local_password_upgrade_failed" {
				if err := us.recordEmergencyAuthAudit(localAdmin, username, meta, emergencyAuthOutcomeSuccess, reason); err != nil {
					if Logger != nil {
						Logger.WithError(err).Error("emergency local authentication denied because its audit record could not be persisted")
					}
					return &model.User{}
				}
				if Logger != nil {
					Logger.WithFields(map[string]interface{}{
						"user_id":   localAdmin.Id,
						"username":  localAdmin.Username,
						"client_ip": meta.ClientIP,
					}).Warn("emergency local administrator authentication succeeded")
				}
				return localAdmin
			}
		}
	}

	if err := us.recordEmergencyAuthAudit(localAdmin, username, meta, emergencyAuthOutcomeDenied, reason); err != nil && Logger != nil {
		Logger.WithError(err).Error("failed to persist denied emergency local authentication audit")
	}
	return &model.User{}
}

func (us *UserService) recordEmergencyAuthAudit(user *model.User, username string, meta EmergencyAuthMetadata, outcome, reason string) error {
	entry := &model.EmergencyAuthAudit{
		Username: strings.TrimSpace(username),
		ClientIP: strings.TrimSpace(meta.ClientIP),
		Client:   strings.TrimSpace(meta.Client),
		Platform: strings.TrimSpace(meta.Platform),
		Outcome:  outcome,
		Reason:   reason,
	}
	if user != nil {
		entry.UserId = user.Id
	}
	if DB == nil {
		return errors.New("database is unavailable")
	}
	return DB.Create(entry).Error
}

// ListEmergencyAuthAudits returns read-only audit records for administrators.
// The page size is capped so the endpoint cannot request an unbounded result.
func ListEmergencyAuthAudits(page, pageSize uint, username, outcome string) (*model.EmergencyAuthAuditList, error) {
	if page == 0 {
		page = 1
	}
	if pageSize == 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	if page > 1000000 {
		return nil, errors.New("page is out of range")
	}
	if outcome != "" && outcome != emergencyAuthOutcomeSuccess && outcome != emergencyAuthOutcomeDenied {
		return nil, errors.New("invalid audit outcome")
	}

	query := DB.Model(&model.EmergencyAuthAudit{})
	if username = strings.TrimSpace(username); username != "" {
		query = query.Where("username LIKE ?", "%"+username+"%")
	}
	if outcome != "" {
		query = query.Where("outcome = ?", outcome)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	result := &model.EmergencyAuthAuditList{}
	if err := query.Order("id DESC").Offset(int((page - 1) * pageSize)).Limit(int(pageSize)).Find(&result.Audits).Error; err != nil {
		return nil, err
	}
	result.Page = int64(page)
	result.PageSize = int64(pageSize)
	result.Total = total
	return result, nil
}
