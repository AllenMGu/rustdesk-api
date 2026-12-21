package service

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-ldap/ldap/v3"
	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/model"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

var (
	ErrUrlParseFailed           = errors.New("UrlParseFailed")
	ErrFileReadFailed           = errors.New("FileReadFailed")
	ErrLdapNotEnabled           = errors.New("LdapNotEnabled")
	ErrLdapUserDisabled         = errors.New("UserDisabledAtLdap")
	ErrLdapUserNotFound         = errors.New("UserNotFound")
	ErrLdapMailNotMatch         = errors.New("MailNotMatch")
	ErrLdapConnectFailed        = errors.New("LdapConnectFailed")
	ErrLdapSearchFailed         = errors.New("LdapSearchRequestFailed")
	ErrLdapTlsFailed            = errors.New("LdapStartTLSFailed")
	ErrLdapBindService          = errors.New("LdapBindServiceFailed")
	ErrLdapBindFailed           = errors.New("LdapBindFailed")
	ErrLdapToLocalUserFailed    = errors.New("LdapToLocalUserFailed")
	ErrLdapCreateUserFailed     = errors.New("LdapCreateUserFailed")
	ErrLdapPasswordNotMatch     = errors.New("PasswordNotMatch")
	ErrLdapGroupNotFound        = errors.New("LdapGroupNotFound")
	ErrLdapGroupAmbiguous       = errors.New("LdapGroupAmbiguous")
	ErrLdapGroupLookupFailed    = errors.New("LdapGroupLookupFailed")
	ErrLdapPermissionSyncFailed = errors.New("LdapPermissionSyncFailed")
	ErrLdapUserSyncFailed       = errors.New("LdapUserSyncFailed")
	ErrLdapUserNotAllowed       = errors.New("LdapUserNotAllowed")
	// ErrLdapSettingsRecoveryRequired marks the safe recovery state of
	// Issue #30 finding 08: saved LDAP settings exist but are unreadable, so
	// directory authentication fails closed instead of silently falling back
	// to the config.yaml/environment baseline.
	ErrLdapSettingsRecoveryRequired = errors.New("LdapSettingsRecoveryRequired")
)

const activeDirectoryMatchingRuleInChain = "1.2.840.113556.1.4.1941"

var ldapAttributePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.-]*$`)

// warnPlaintextLDAP limits the plaintext-scheme notice to one line per
// process; plaintext LDAP stays an explicit, optional compatibility choice
// (Issue #30 finding 09) rather than an enforced rejection.
var warnPlaintextLDAP sync.Once

// ldapTlsVerifyEnabled resolves the optional certificate-verification
// setting: unset (nil) defaults to verifying when TLS is used, and an
// explicit false remains available as a compatibility opt-out for
// self-signed or test directories.
func ldapTlsVerifyEnabled(cfg *config.Ldap) bool {
	return cfg == nil || cfg.TlsVerify == nil || *cfg.TlsVerify
}

// ldapConnection is the subset of the LDAP client used by authentication.
// Keeping it as an interface allows deterministic failure-path tests.
type ldapConnection interface {
	Bind(username, password string) error
	Search(searchRequest *ldap.SearchRequest) (*ldap.SearchResult, error)
	Close() error
}

// LdapService authenticates users against an atomic LDAP configuration
// snapshot. The snapshot can be replaced by the admin settings API without
// racing concurrent logins.
type LdapService struct {
	configManager *ldapConfigManager
	dialer        func(*config.Ldap) (ldapConnection, error)
}

func NewLdapService(base config.Ldap, logger *log.Logger) *LdapService {
	return &LdapService{configManager: newLDAPConfigManager(base, logger)}
}

func (ls *LdapService) currentConfig() *config.Ldap {
	if ls != nil && ls.configManager != nil {
		return ls.configManager.config()
	}
	if Config != nil {
		return cloneLDAPConfig(normalizeLDAPConfig(Config.Ldap))
	}
	return cloneLDAPConfig(normalizeLDAPConfig(config.Ldap{}))
}

func (ls *LdapService) Enabled() bool {
	return ls.currentConfig().Enable
}

func (ls *LdapService) EmergencyLocalAdminEnabled() bool {
	return ls.currentConfig().EmergencyLocalAdmin
}

// SettingsRecoveryActive reports whether saved LDAP settings are unreadable
// and the service is in the explicit safe recovery state (Issue #30 finding
// 08). While active, directory authentication and mapping fail closed.
func (ls *LdapService) SettingsRecoveryActive() bool {
	return ls != nil && ls.configManager != nil && ls.configManager.recoveryActive()
}

// IsEmergencyLocalAdminUsername checks the deployment-owned exact username
// allowlist. It reserves these names even while break-glass login is disabled.
func normalizeEmergencyUsername(username string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(username), " ", ""))
}

func emergencyLocalAdminUsernameInConfig(cfg *config.Ldap, username string) bool {
	username = normalizeEmergencyUsername(username)
	if cfg == nil || username == "" {
		return false
	}
	for _, allowed := range cfg.EmergencyLocalAdminUsers {
		if normalizeEmergencyUsername(allowed) == username {
			return true
		}
	}
	return false
}

func (ls *LdapService) IsEmergencyLocalAdminAccount(user *model.User) bool {
	return user != nil && (user.IsEmergencyAdmin || emergencyLocalAdminUsernameInConfig(ls.currentConfig(), user.Username))
}

func (ls *LdapService) IsEmergencyLocalAdminUsername(username string) bool {
	if emergencyLocalAdminUsernameInConfig(ls.currentConfig(), username) {
		return true
	}
	username = normalizeEmergencyUsername(username)
	if username == "" || DB == nil {
		return false
	}
	var user model.User
	if err := DB.Select("is_emergency_admin").Where("LOWER(username) = ?", username).First(&user).Error; err != nil {
		return false
	}
	return user.IsEmergencyAdmin
}

func (ls *LdapService) EmergencyLocalAdminAllowed(username string) bool {
	cfg := ls.currentConfig()
	return cfg.EmergencyLocalAdmin && emergencyLocalAdminUsernameInConfig(cfg, username)
}

func (ls *LdapService) SettingsDocument() LdapSettingsDocument {
	return ls.configManager.document()
}

func (ls *LdapService) SaveSettings(req LdapSaveRequest) (LdapSettingsDocument, error) {
	cfg := ldapConfigFromEditable(req.Config)
	current := ls.currentConfig()
	if req.ClearBindPassword {
		cfg.BindPassword = ""
	} else if req.BindPassword != "" {
		cfg.BindPassword = req.BindPassword
	} else {
		cfg.BindPassword = current.BindPassword
	}
	applyLDAPEnvironmentOverrides(&cfg, *current)
	if err := ls.ValidateConfig(&cfg); err != nil {
		return LdapSettingsDocument{}, err
	}
	return ls.configManager.save(req)
}

func (ls *LdapService) RollbackSettings() (LdapSettingsDocument, error) {
	return ls.configManager.rollback()
}

// LdapUser represents user attributes returned by LDAP.
type LdapUser struct {
	Dn              string   `json:"dn"`
	Username        string   `json:"username"`
	Email           string   `json:"email"`
	FirstName       string   `json:"first_name"`
	LastName        string   `json:"last_name"`
	MemberOf        []string `json:"-"`
	EnableAttrValue string   `json:"-"`
	Enabled         bool     `json:"enabled"`
}

func (lu *LdapUser) Name() string {
	return strings.TrimSpace(fmt.Sprintf("%s %s", lu.FirstName, lu.LastName))
}

func (lu *LdapUser) ToUser(u *model.User) *model.User {
	if u == nil {
		u = &model.User{}
	}
	u.Username = lu.Username
	u.Email = lu.Email
	u.Nickname = lu.Name()
	if lu.Enabled {
		u.Status = model.COMMON_STATUS_ENABLE
	} else {
		u.Status = model.COMMON_STATUS_DISABLED
	}
	return u
}

func (ls *LdapService) tlsConfig(cfg *config.Ldap, parsedURL *url.URL) (*tls.Config, error) {
	tlsConfig := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         parsedURL.Hostname(),
		InsecureSkipVerify: !ldapTlsVerifyEnabled(cfg), // #nosec G402 -- explicitly controlled by the administrator.
	}
	if cfg.TlsCaFile == "" {
		return tlsConfig, nil
	}
	caCert, err := os.ReadFile(cfg.TlsCaFile)
	if err != nil {
		return nil, errors.Join(ErrFileReadFailed, err)
	}
	caCertPool := x509.NewCertPool()
	if !caCertPool.AppendCertsFromPEM(caCert) {
		return nil, errors.Join(ErrLdapTlsFailed, errors.New("failed to append CA certificate"))
	}
	tlsConfig.RootCAs = caCertPool
	return tlsConfig, nil
}

func (ls *LdapService) dial(cfg *config.Ldap) (ldapConnection, error) {
	if ls != nil && ls.dialer != nil {
		return ls.dialer(cfg)
	}
	return ls.dialLDAP(cfg)
}

func (ls *LdapService) dialLDAP(cfg *config.Ldap) (ldapConnection, error) {
	parsedURL, err := url.Parse(cfg.Url)
	if err != nil {
		return nil, errors.Join(ErrUrlParseFailed, err)
	}
	if parsedURL.Host == "" || (parsedURL.Scheme != "ldap" && parsedURL.Scheme != "ldaps") {
		return nil, errors.Join(ErrUrlParseFailed, errors.New("LDAP URL must use ldap:// or ldaps:// and include a host"))
	}
	if parsedURL.Scheme == "ldap" {
		// Issue #30 finding 09: plaintext LDAP is not enforced away — it
		// remains an explicit deployment choice for compatibility — but the
		// operator is warned once that credentials and directory data travel
		// unencrypted. A TLS connection failure is never retried as plaintext.
		warnPlaintextLDAP.Do(func() {
			if Logger != nil {
				Logger.Warn("LDAP is configured with the plaintext ldap:// scheme; credentials and directory data are not encrypted. Prefer ldaps:// (optionally with tls-ca-file), or keep this explicit compatibility choice.")
			}
		})
	}

	dialer := &net.Dialer{Timeout: cfg.ConnectTimeout}
	options := []ldap.DialOpt{ldap.DialWithDialer(dialer)}
	if parsedURL.Scheme == "ldaps" {
		tlsConfig, err := ls.tlsConfig(cfg, parsedURL)
		if err != nil {
			return nil, err
		}
		options = append(options, ldap.DialWithTLSConfig(tlsConfig))
	}
	conn, err := ldap.DialURL(cfg.Url, options...)
	if err != nil {
		return nil, errors.Join(ErrLdapConnectFailed, err)
	}
	conn.SetTimeout(cfg.OperationTimeout)
	return conn, nil
}

func (ls *LdapService) connectAndBind(cfg *config.Ldap, username, password string) (ldapConnection, error) {
	conn, err := ls.dial(cfg)
	if err != nil {
		return nil, err
	}
	if username != "" || password != "" {
		if username == "" || password == "" {
			conn.Close()
			return nil, errors.Join(ErrLdapBindService, errors.New("bind DN and password must both be set"))
		}
		if err := conn.Bind(username, password); err != nil {
			conn.Close()
			return nil, errors.Join(ErrLdapBindService, err)
		}
	}
	return conn, nil
}

func (ls *LdapService) connectAndBindAdmin(cfg *config.Ldap) (ldapConnection, error) {
	return ls.connectAndBind(cfg, cfg.BindDn, cfg.BindPassword)
}

func (ls *LdapService) verifyCredentials(cfg *config.Ldap, username, password string) error {
	if strings.TrimSpace(username) == "" || password == "" {
		return ErrLdapPasswordNotMatch
	}
	ldapConn, err := ls.connectAndBind(cfg, username, password)
	if err != nil {
		return ErrLdapPasswordNotMatch
	}
	ldapConn.Close()
	return nil
}

func (ls *LdapService) Authenticate(username, password string) (*model.User, error) {
	if ls.SettingsRecoveryActive() {
		return nil, ErrLdapSettingsRecoveryRequired
	}
	cfg := ls.currentConfig()
	ldapUser, err := ls.getUserInfoByUsername(cfg, username)
	if err != nil {
		return nil, err
	}
	if ls.IsEmergencyLocalAdminUsername(ldapUser.Username) {
		return nil, ErrLdapEmergencyAccountReserved
	}
	isAdmin, err := ls.authorizeLDAPUser(cfg, ldapUser)
	if err != nil {
		return nil, err
	}
	if err := ls.verifyCredentials(cfg, ldapUser.Dn, password); err != nil {
		return nil, err
	}
	user, err := ls.mapToLocalUserWithRole(cfg, ldapUser, isAdmin)
	if err != nil {
		return nil, errors.Join(ErrLdapToLocalUserFailed, err)
	}
	return user, nil
}

// authorizeLDAPUser is shared by password login, mapping, and session checks.
func (ls *LdapService) authorizeLDAPUser(cfg *config.Ldap, user *LdapUser) (bool, error) {
	if user == nil || !user.Enabled {
		return false, ErrLdapUserDisabled
	}
	isAdmin, err := ls.isUserAdmin(cfg, user)
	if err != nil {
		return false, errors.Join(ErrLdapPermissionSyncFailed, err)
	}
	if !isAdmin && strings.TrimSpace(cfg.User.AllowGroup) != "" {
		allowed, err := ls.isUserInGroup(cfg, user, cfg.User.AllowGroup)
		if err != nil {
			return false, errors.Join(ErrLdapPermissionSyncFailed, err)
		}
		if !allowed {
			return false, ErrLdapUserNotAllowed
		}
	}
	return isAdmin, nil
}

func (ls *LdapService) resolveGroupDN(cfg *config.Ldap, group string) (string, error) {
	group = strings.TrimSpace(group)
	if group == "" {
		return "", ErrLdapGroupNotFound
	}
	if _, err := ldap.ParseDN(group); err == nil && strings.Contains(group, "=") {
		return group, nil
	}
	escaped := ldap.EscapeFilter(group)
	request := ldap.NewSearchRequest(
		cfg.BaseDn,
		ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases,
		2,
		operationLimitSeconds(cfg),
		false,
		fmt.Sprintf("(&(objectClass=group)(|(cn=%s)(sAMAccountName=%s)))", escaped, escaped),
		[]string{"dn"},
		nil,
	)
	result, err := ls.searchResult(cfg, request)
	if err != nil {
		return "", errors.Join(ErrLdapGroupLookupFailed, err)
	}
	switch len(result.Entries) {
	case 0:
		return "", ErrLdapGroupNotFound
	case 1:
		return result.Entries[0].DN, nil
	default:
		return "", ErrLdapGroupAmbiguous
	}
}

func (ls *LdapService) isUserInGroup(cfg *config.Ldap, ldapUser *LdapUser, group string) (bool, error) {
	if ldapUser == nil {
		return false, errors.New("LDAP user is required for group membership lookup")
	}
	groupDN, err := ls.resolveGroupDN(cfg, group)
	if err != nil {
		return false, err
	}
	for _, memberOf := range ldapUser.MemberOf {
		if strings.EqualFold(memberOf, groupDN) {
			return true, nil
		}
	}

	if cfg.NestedGroups {
		request := ldap.NewSearchRequest(
			ldapUser.Dn,
			ldap.ScopeBaseObject,
			ldap.NeverDerefAliases,
			1,
			operationLimitSeconds(cfg),
			false,
			fmt.Sprintf("(memberOf:%s:=%s)", activeDirectoryMatchingRuleInChain, ldap.EscapeFilter(groupDN)),
			[]string{"dn"},
			nil,
		)
		result, err := ls.searchResult(cfg, request)
		if err != nil {
			return false, errors.Join(ErrLdapGroupLookupFailed, err)
		}
		if len(result.Entries) > 0 {
			return true, nil
		}
	}

	request := ldap.NewSearchRequest(
		groupDN,
		ldap.ScopeBaseObject,
		ldap.NeverDerefAliases,
		1,
		operationLimitSeconds(cfg),
		false,
		fmt.Sprintf("(member=%s)", ldap.EscapeFilter(ldapUser.Dn)),
		[]string{"dn"},
		nil,
	)
	result, err := ls.searchResult(cfg, request)
	if err != nil {
		return false, errors.Join(ErrLdapGroupLookupFailed, err)
	}
	return len(result.Entries) > 0, nil
}

func (ls *LdapService) mapToLocalUser(cfg *config.Ldap, lu *LdapUser) (*model.User, error) {
	isAdmin, err := ls.authorizeLDAPUser(cfg, lu)
	if err != nil {
		return nil, err
	}
	return ls.mapToLocalUserWithRole(cfg, lu, isAdmin)
}

// mapToLocalUserWithRole persists LDAP-managed authorization before returning
// a local account. The two synchronization concerns are strictly decoupled
// (Issue #30 finding 25): profile sync (email/nickname) follows User.Sync
// only, while role (admin) sync follows the admin-group configuration alone —
// when an admin group is configured, its role is always synchronized on every
// login, even when profile synchronization is disabled, and the role-origin
// marker records that the directory granted it. The profile switch can never
// disable permission synchronization. Without an admin group the directory
// grants no roles, so local roles stay locally managed regardless of the
// profile switch — the profile switch must not silently demote locally
// promoted administrators; accounts whose role was granted by a previously
// configured admin group keep the marker, and session checks fail closed for
// them until the group is reconfigured or they are demoted.
func (ls *LdapService) mapToLocalUserWithRole(cfg *config.Ldap, lu *LdapUser, isAdmin bool) (*model.User, error) {
	if lu == nil || strings.TrimSpace(lu.Username) == "" {
		return nil, errors.Join(ErrLdapUserSyncFailed, errors.New("LDAP username is required"))
	}
	if ls.IsEmergencyLocalAdminUsername(lu.Username) {
		return nil, errors.Join(ErrLdapUserSyncFailed, ErrLdapEmergencyAccountReserved)
	}

	localUser := &model.User{}
	err := DB.Transaction(func(tx *gorm.DB) error {
		err := tx.Where("username = ?", lu.Username).First(localUser).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			localUser = lu.ToUser(nil)
			localUser.AuthSource = model.AuthSourceLDAP
			localUser.IsAdmin = &isAdmin
			localUser.LdapAdminManaged = isAdmin && strings.TrimSpace(cfg.User.AdminGroup) != ""
			localUser.GroupId = 1
			if err := tx.Create(localUser).Error; err != nil {
				return errors.Join(ErrLdapCreateUserFailed, err)
			}
			return nil
		}
		if err != nil {
			return err
		}

		// Never re-enable an account disabled by a local administrator.
		oldAdmin := localUser.IsAdmin != nil && *localUser.IsAdmin
		managedRole := strings.TrimSpace(cfg.User.AdminGroup) != ""
		updates := map[string]interface{}{"auth_source": model.AuthSourceLDAP}
		if cfg.User.Sync {
			localUser.Email = lu.Email
			localUser.Nickname = lu.Name()
			updates["email"] = lu.Email
			updates["nickname"] = lu.Name()
		}
		// Issue #30 finding 25: role synchronization is driven solely by the
		// admin-group configuration — never by the profile-sync switch. The
		// old `managedRole || cfg.User.Sync` coupling let the profile switch
		// hijack permission sync: with no admin group and Sync=true every
		// login demoted locally promoted LDAP administrators to non-admin.
		if managedRole {
			if oldAdmin && !isAdmin {
				// Issue #30 finding 11: block demoting the last enabled
				// administrator; disabled admin rows do not count as effective
				// coverage. The count runs inside the mapping transaction.
				if localUser.Status == model.COMMON_STATUS_ENABLE {
					adminIDs, err := lockedEnabledAdminIDs(tx)
					if err != nil {
						return err
					}
					if otherEnabledAdmins(adminIDs, localUser.Id) == 0 {
						return errors.New("The last admin user cannot be disabled or demoted")
					}
				}
			}
			localUser.IsAdmin = &isAdmin
			updates["is_admin"] = isAdmin
			// Record the role origin so a later removal of the admin group
			// configuration can be detected and fail closed for accounts whose
			// administrator role was granted by the directory.
			updates["ldap_admin_managed"] = isAdmin
		}
		if localUser.AuthSource != model.AuthSourceLDAP || oldAdmin != (localUser.IsAdmin != nil && *localUser.IsAdmin) {
			if err := tx.Where("user_id = ?", localUser.Id).Delete(&model.UserToken{}).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(localUser).Updates(updates).Error; err != nil {
			return err
		}
		localUser.AuthSource = model.AuthSourceLDAP
		return nil
	})
	if err != nil {
		return nil, errors.Join(ErrLdapUserSyncFailed, err)
	}
	return localUser, nil
}

func (ls *LdapService) IsUsernameExists(username string) bool {
	cfg := ls.currentConfig()
	if !cfg.Enable {
		return false
	}
	sr, err := ls.usernameSearchResult(cfg, username)
	return err == nil && len(sr.Entries) > 0
}

func (ls *LdapService) IsEmailExists(email string) bool {
	cfg := ls.currentConfig()
	if !cfg.Enable {
		return false
	}
	sr, err := ls.emailSearchResult(cfg, email)
	return err == nil && len(sr.Entries) > 0
}

func (ls *LdapService) GetUserInfoByUsernameLdap(username string) (*LdapUser, error) {
	return ls.getUserInfoByUsername(ls.currentConfig(), username)
}

func (ls *LdapService) getUserInfoByUsername(cfg *config.Ldap, username string) (*LdapUser, error) {
	if ls.SettingsRecoveryActive() {
		return nil, ErrLdapSettingsRecoveryRequired
	}
	if !cfg.Enable {
		return nil, ErrLdapNotEnabled
	}
	sr, err := ls.usernameSearchResult(cfg, username)
	if err != nil {
		return nil, errors.Join(ErrLdapSearchFailed, err)
	}
	switch len(sr.Entries) {
	case 0:
		return nil, ErrLdapUserNotFound
	case 1:
		return ls.userResultToLdapUser(cfg, sr.Entries[0]), nil
	default:
		return nil, ErrLdapUserAmbiguous
	}
}

func (ls *LdapService) GetUserInfoByUsernameLocal(username string) (*model.User, error) {
	cfg := ls.currentConfig()
	ldapUser, err := ls.getUserInfoByUsername(cfg, username)
	if err != nil {
		return &model.User{}, err
	}
	return ls.mapToLocalUser(cfg, ldapUser)
}

func (ls *LdapService) GetUserInfoByEmailLdap(email string) (*LdapUser, error) {
	return ls.getUserInfoByEmail(ls.currentConfig(), email)
}

func (ls *LdapService) getUserInfoByEmail(cfg *config.Ldap, email string) (*LdapUser, error) {
	if ls.SettingsRecoveryActive() {
		return nil, ErrLdapSettingsRecoveryRequired
	}
	if !cfg.Enable {
		return nil, ErrLdapNotEnabled
	}
	sr, err := ls.emailSearchResult(cfg, email)
	if err != nil {
		return nil, errors.Join(ErrLdapSearchFailed, err)
	}
	switch len(sr.Entries) {
	case 0:
		return nil, ErrLdapUserNotFound
	case 1:
		return ls.userResultToLdapUser(cfg, sr.Entries[0]), nil
	default:
		return nil, ErrLdapUserAmbiguous
	}
}

func (ls *LdapService) GetUserInfoByEmailLocal(email string) (*model.User, error) {
	cfg := ls.currentConfig()
	ldapUser, err := ls.getUserInfoByEmail(cfg, email)
	if err != nil {
		return &model.User{}, err
	}
	return ls.mapToLocalUser(cfg, ldapUser)
}

func (ls *LdapService) usernameSearchResult(cfg *config.Ldap, username string) (*ldap.SearchResult, error) {
	fields := ls.fieldUsernames(cfg)
	filters := make([]string, 0, len(fields))
	for _, field := range fields {
		filters = append(filters, ls.filterField(field, username))
	}
	filter := filters[0]
	if len(filters) > 1 {
		filter = "(|" + strings.Join(filters, "") + ")"
	}
	return ls.searchResult(cfg, ls.buildUserSearchRequest(cfg, filter))
}

func (ls *LdapService) emailSearchResult(cfg *config.Ldap, email string) (*ldap.SearchResult, error) {
	return ls.searchResult(cfg, ls.buildUserSearchRequest(cfg, ls.filterField(ls.fieldEmail(cfg), email)))
}

func (ls *LdapService) searchResult(cfg *config.Ldap, searchRequest *ldap.SearchRequest) (*ldap.SearchResult, error) {
	ldapConn, err := ls.connectAndBindAdmin(cfg)
	if err != nil {
		return nil, err
	}
	defer ldapConn.Close()
	return ldapConn.Search(searchRequest)
}

func operationLimitSeconds(cfg *config.Ldap) int {
	seconds := int(cfg.OperationTimeout / time.Second)
	if seconds < 1 {
		return 1
	}
	return seconds
}

func (ls *LdapService) buildUserSearchRequest(cfg *config.Ldap, filter string) *ldap.SearchRequest {
	filterConfig := cfg.User.Filter
	if filterConfig == "" {
		filterConfig = "(objectClass=person)"
	}
	return ldap.NewSearchRequest(
		ls.baseDnUser(cfg),
		ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases,
		2,
		operationLimitSeconds(cfg),
		false,
		fmt.Sprintf("(&%s%s)", filterConfig, filter),
		ls.buildUserAttributes(cfg),
		nil,
	)
}

func appendUniqueAttribute(attributes []string, field string) []string {
	if field == "" {
		return attributes
	}
	for _, existing := range attributes {
		if strings.EqualFold(existing, field) {
			return attributes
		}
	}
	return append(attributes, field)
}

func (ls *LdapService) buildUserAttributes(cfg *config.Ldap) []string {
	attributes := []string{"dn"}
	for _, field := range ls.fieldUsernames(cfg) {
		attributes = appendUniqueAttribute(attributes, field)
	}
	attributes = appendUniqueAttribute(attributes, ls.fieldEmail(cfg))
	attributes = appendUniqueAttribute(attributes, ls.fieldFirstName(cfg))
	attributes = appendUniqueAttribute(attributes, ls.fieldLastName(cfg))
	attributes = appendUniqueAttribute(attributes, "memberOf")
	attributes = appendUniqueAttribute(attributes, cfg.User.EnableAttr)
	return attributes
}

func (ls *LdapService) userResultToLdapUser(cfg *config.Ldap, entry *ldap.Entry) *LdapUser {
	lu := &LdapUser{
		Dn:              entry.DN,
		Username:        entry.GetAttributeValue(ls.fieldUsername(cfg)),
		Email:           entry.GetAttributeValue(ls.fieldEmail(cfg)),
		FirstName:       entry.GetAttributeValue(ls.fieldFirstName(cfg)),
		LastName:        entry.GetAttributeValue(ls.fieldLastName(cfg)),
		MemberOf:        entry.GetAttributeValues("memberOf"),
		EnableAttrValue: entry.GetAttributeValue(cfg.User.EnableAttr),
	}
	ls.isUserEnabled(cfg, lu)
	return lu
}

func (ls *LdapService) filterField(field, value string) string {
	return fmt.Sprintf("(%s=%s)", field, ldap.EscapeFilter(value))
}

func (ls *LdapService) fieldUsernames(cfg *config.Ldap) []string {
	raw := cfg.User.Username
	if strings.TrimSpace(raw) == "" {
		return []string{"uid"}
	}
	fields := make([]string, 0, 2)
	for _, field := range strings.Split(raw, ",") {
		field = strings.TrimSpace(field)
		if field != "" {
			fields = append(fields, field)
		}
	}
	if len(fields) == 0 {
		return []string{"uid"}
	}
	return fields
}

func (ls *LdapService) fieldUsername(cfg *config.Ldap) string { return ls.fieldUsernames(cfg)[0] }
func (ls *LdapService) fieldEmail(cfg *config.Ldap) string {
	if cfg.User.Email == "" {
		return "mail"
	}
	return cfg.User.Email
}
func (ls *LdapService) fieldFirstName(cfg *config.Ldap) string {
	if cfg.User.FirstName == "" {
		return "givenName"
	}
	return cfg.User.FirstName
}
func (ls *LdapService) fieldLastName(cfg *config.Ldap) string {
	if cfg.User.LastName == "" {
		return "sn"
	}
	return cfg.User.LastName
}
func (ls *LdapService) baseDnUser(cfg *config.Ldap) string {
	if cfg.User.BaseDn == "" {
		return cfg.BaseDn
	}
	return cfg.User.BaseDn
}

func (ls *LdapService) isUserAdmin(cfg *config.Ldap, ldapUser *LdapUser) (bool, error) {
	if strings.TrimSpace(cfg.User.AdminGroup) == "" {
		return false, nil
	}
	return ls.isUserInGroup(cfg, ldapUser, cfg.User.AdminGroup)
}

func (ls *LdapService) isUserEnabled(cfg *config.Ldap, ldapUser *LdapUser) bool {
	enableAttr := cfg.User.EnableAttr
	enableAttrValue := cfg.User.EnableAttrValue
	if enableAttr == "" || enableAttrValue == "" {
		ldapUser.Enabled = true
		return true
	}
	if strings.EqualFold(enableAttr, "userAccountControl") {
		userAccountControl, err := strconv.Atoi(ldapUser.EnableAttrValue)
		if err != nil {
			ldapUser.Enabled = false
			return false
		}
		ldapUser.Enabled = userAccountControl&0x2 == 0
		return ldapUser.Enabled
	}
	ldapUser.Enabled = ldapUser.EnableAttrValue == enableAttrValue
	return ldapUser.Enabled
}

func (ls *LdapService) ValidateConfig(cfg *config.Ldap) error {
	if cfg == nil {
		return errors.New("LDAP configuration is required")
	}
	for _, username := range cfg.EmergencyLocalAdminUsers {
		if username == "" || len(username) > 128 || strings.ContainsAny(username, "*?") {
			return errors.New("emergency local admin usernames must be explicit values of 1-128 characters without wildcards")
		}
	}
	if cfg.Enable && cfg.EmergencyLocalAdmin && len(cfg.EmergencyLocalAdminUsers) == 0 {
		return errors.New("emergency local admin fallback requires at least one emergency-local-admin-users entry")
	}
	if cfg.ConnectTimeout < time.Second || cfg.ConnectTimeout > 120*time.Second {
		return errors.New("connect timeout must be between 1 and 120 seconds")
	}
	if cfg.OperationTimeout < time.Second || cfg.OperationTimeout > 120*time.Second {
		return errors.New("operation timeout must be between 1 and 120 seconds")
	}
	if !cfg.Enable && strings.TrimSpace(cfg.Url) == "" {
		return nil
	}
	parsedURL, err := url.Parse(cfg.Url)
	if err != nil || parsedURL.Host == "" || (parsedURL.Scheme != "ldap" && parsedURL.Scheme != "ldaps") {
		return errors.New("LDAP URL must use ldap:// or ldaps:// and include a host")
	}
	if cfg.BaseDn == "" {
		return errors.New("base DN is required")
	}
	if _, err := ldap.ParseDN(cfg.BaseDn); err != nil {
		return fmt.Errorf("invalid base DN: %w", err)
	}
	if cfg.User.BaseDn != "" {
		if _, err := ldap.ParseDN(cfg.User.BaseDn); err != nil {
			return fmt.Errorf("invalid user base DN: %w", err)
		}
	}
	if cfg.BindDn != "" {
		if _, err := ldap.ParseDN(cfg.BindDn); err != nil && !strings.Contains(cfg.BindDn, "@") {
			return fmt.Errorf("invalid bind DN: %w", err)
		}
	}
	if cfg.Enable && (cfg.BindDn == "") != (cfg.BindPassword == "") {
		return errors.New("bind DN and bind password must both be set, or both be empty for anonymous search")
	}
	filter := cfg.User.Filter
	if filter == "" {
		filter = "(objectClass=person)"
	}
	if _, err := ldap.CompileFilter(filter); err != nil {
		return fmt.Errorf("invalid user filter: %w", err)
	}
	attributes := append([]string{}, ls.fieldUsernames(cfg)...)
	attributes = append(attributes, ls.fieldEmail(cfg), ls.fieldFirstName(cfg), ls.fieldLastName(cfg))
	if cfg.User.EnableAttr != "" {
		attributes = append(attributes, cfg.User.EnableAttr)
	}
	for _, attribute := range attributes {
		if !ldapAttributePattern.MatchString(attribute) {
			return fmt.Errorf("invalid LDAP attribute %q", attribute)
		}
	}
	return nil
}

type LdapTestRequest struct {
	Config       LdapEditableConfig `json:"config"`
	BindPassword string             `json:"bind_password"`
	TestUsername string             `json:"test_username"`
	TestPassword string             `json:"test_password"`
}

type LdapTestStep struct {
	Name    string `json:"name"`
	Success bool   `json:"success"`
	Message string `json:"message"`
}

type LdapTestResult struct {
	Success bool           `json:"success"`
	Steps   []LdapTestStep `json:"steps"`
	User    *LdapUser      `json:"user,omitempty"`
	IsAdmin bool           `json:"is_admin"`

	// IsAllowed reports whether the account passes the group authorization
	// rules used by real logins.
	IsAllowed bool `json:"is_allowed"`

	// AccountEnabled explicitly reports whether the directory account passed
	// the enable check that real logins enforce (Issue #30 finding 20).
	AccountEnabled bool `json:"account_enabled"`

	// PasswordTested explicitly reports whether the supplied test password
	// was verified against the directory (Issue #30 finding 20). Every real
	// login verifies credentials even when a configuration test omits them.
	PasswordTested bool `json:"password_tested"`
}

func (ls *LdapService) TestConfiguration(req LdapTestRequest) LdapTestResult {
	result := LdapTestResult{Success: false}
	if ls.SettingsRecoveryActive() {
		result.Steps = append(result.Steps, LdapTestStep{Name: "recovery", Message: "saved LDAP settings are unreadable; restore the settings file or key and restart before testing or saving configuration"})
		return result
	}
	cfg := ldapConfigFromEditable(req.Config)
	current := ls.currentConfig()
	if req.BindPassword != "" {
		cfg.BindPassword = req.BindPassword
	} else {
		cfg.BindPassword = current.BindPassword
	}
	applyLDAPEnvironmentOverrides(&cfg, *current)
	if err := ls.ValidateConfig(&cfg); err != nil {
		result.Steps = append(result.Steps, LdapTestStep{Name: "validation", Message: err.Error()})
		return result
	}
	result.Steps = append(result.Steps, LdapTestStep{Name: "validation", Success: true, Message: "configuration is valid"})

	conn, err := ls.connectAndBindAdmin(&cfg)
	if err != nil {
		result.Steps = append(result.Steps, LdapTestStep{Name: "service_bind", Message: err.Error()})
		return result
	}
	conn.Close()
	result.Steps = append(result.Steps, LdapTestStep{Name: "service_bind", Success: true, Message: "connected and bound successfully"})

	if strings.TrimSpace(req.TestUsername) == "" {
		result.Success = true
		return result
	}
	searchResult, err := ls.usernameSearchResult(&cfg, req.TestUsername)
	if err != nil {
		result.Steps = append(result.Steps, LdapTestStep{Name: "user_search", Message: err.Error()})
		return result
	}
	if len(searchResult.Entries) != 1 {
		result.Steps = append(result.Steps, LdapTestStep{Name: "user_search", Message: ErrLdapUserNotFound.Error()})
		return result
	}
	user := ls.userResultToLdapUser(&cfg, searchResult.Entries[0])
	result.User = user
	result.Steps = append(result.Steps, LdapTestStep{Name: "user_search", Success: true, Message: "user found"})

	// Issue #30 finding 20: mirror the real login rules so a passing test
	// implies a passing login. Authenticate rejects reserved emergency
	// usernames and disabled directory accounts before group authorization.
	if ls.IsEmergencyLocalAdminUsername(user.Username) {
		result.Steps = append(result.Steps, LdapTestStep{
			Name:    "reserved_account",
			Message: ErrLdapEmergencyAccountReserved.Error() + ": reserved emergency-local-admin usernames cannot authenticate through LDAP",
		})
		return result
	}
	result.AccountEnabled = user.Enabled
	if !result.AccountEnabled {
		result.Steps = append(result.Steps, LdapTestStep{
			Name:    "account_status",
			Message: ErrLdapUserDisabled.Error() + ": the directory account is disabled; logins will be rejected",
		})
		return result
	}
	result.Steps = append(result.Steps, LdapTestStep{Name: "account_status", Success: true, Message: "account is enabled"})

	result.IsAdmin, err = ls.isUserAdmin(&cfg, user)
	if err != nil {
		result.Steps = append(result.Steps, LdapTestStep{Name: "group_access", Message: err.Error()})
		return result
	}
	result.IsAllowed = result.IsAdmin || cfg.User.AllowGroup == ""
	if !result.IsAllowed {
		result.IsAllowed, err = ls.isUserInGroup(&cfg, user, cfg.User.AllowGroup)
		if err != nil {
			result.Steps = append(result.Steps, LdapTestStep{Name: "group_access", Message: err.Error()})
			return result
		}
	}
	if !result.IsAllowed {
		result.Steps = append(result.Steps, LdapTestStep{Name: "group_access", Message: "user is not in an allowed group"})
		return result
	}
	result.Steps = append(result.Steps, LdapTestStep{Name: "group_access", Success: true, Message: "group access granted"})
	if req.TestPassword != "" {
		if err := ls.verifyCredentials(&cfg, user.Dn, req.TestPassword); err != nil {
			result.Steps = append(result.Steps, LdapTestStep{Name: "user_bind", Message: err.Error()})
			return result
		}
		result.PasswordTested = true
		result.Steps = append(result.Steps, LdapTestStep{Name: "user_bind", Success: true, Message: "user credentials are valid"})
	} else {
		// Issue #30 finding 20: state explicitly that the password was not
		// verified — real logins always verify credentials.
		result.Steps = append(result.Steps, LdapTestStep{
			Name:    "user_bind",
			Success: true,
			Message: "password not provided; every login verifies the user's credentials",
		})
	}
	result.Success = true
	return result
}
