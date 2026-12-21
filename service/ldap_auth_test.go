package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/utils"
)

type ldapAuthTestConnection struct {
	searchFn  func(*ldap.SearchRequest) (*ldap.SearchResult, error)
	bindCalls *int
	bindErr   error
}

func (c *ldapAuthTestConnection) Bind(username, password string) error {
	if c.bindCalls != nil {
		(*c.bindCalls)++
	}
	return c.bindErr
}

func (c *ldapAuthTestConnection) Search(request *ldap.SearchRequest) (*ldap.SearchResult, error) {
	if c.searchFn == nil {
		return &ldap.SearchResult{}, nil
	}
	return c.searchFn(request)
}

func (c *ldapAuthTestConnection) Close() error { return nil }

func ldapAuthTestConfig() config.Ldap {
	return config.Ldap{
		Enable:           true,
		Url:              "ldap://ldap.example.test:389",
		BaseDn:           "DC=example,DC=test",
		ConnectTimeout:   time.Second,
		OperationTimeout: time.Second,
		User: config.LdapUser{
			Username: "uid",
			Filter:   "(objectClass=person)",
		},
	}
}

func ldapAuthTestUserResult() *ldap.SearchResult {
	entry := ldap.NewEntry(
		"uid=alice,OU=Users,DC=example,DC=test",
		map[string][]string{
			"uid":       {"alice"},
			"mail":      {"alice@example.test"},
			"givenName": {"Alice"},
			"sn":        {"Example"},
		},
	)
	return &ldap.SearchResult{Entries: []*ldap.Entry{entry}}
}

func newLDAPAuthTestService(
	cfg config.Ldap,
	searchFn func(*ldap.SearchRequest) (*ldap.SearchResult, error),
	bindCalls *int,
) *LdapService {
	ldapService := NewLdapService(cfg, nil)
	ldapService.dialer = func(*config.Ldap) (ldapConnection, error) {
		return &ldapAuthTestConnection{
			searchFn:  searchFn,
			bindCalls: bindCalls,
		}, nil
	}
	return ldapService
}

func TestLDAPAuthenticateFailsClosedOnGroupLookupErrors(t *testing.T) {
	adminGroupDN := "CN=RustDesk Admins,OU=Groups,DC=example,DC=test"
	allowGroupDN := "CN=RustDesk Users,OU=Groups,DC=example,DC=test"

	for _, test := range []struct {
		name       string
		adminGroup string
		allowGroup string
	}{
		{name: "admin group lookup", adminGroup: adminGroupDN},
		{name: "admin group name resolution", adminGroup: "RustDesk Admins"},
		{name: "allow group lookup", allowGroup: allowGroupDN},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := ldapAuthTestConfig()
			cfg.User.AdminGroup = test.adminGroup
			cfg.User.AllowGroup = test.allowGroup
			bindCalls := 0
			ldapService := newLDAPAuthTestService(
				cfg,
				func(request *ldap.SearchRequest) (*ldap.SearchResult, error) {
					if strings.Contains(request.Filter, "(uid=alice)") {
						return ldapAuthTestUserResult(), nil
					}
					return nil, errors.New("injected LDAP group search failure")
				},
				&bindCalls,
			)

			_, err := ldapService.Authenticate("alice", "ldap-password")
			if !errors.Is(err, ErrLdapPermissionSyncFailed) {
				t.Fatalf("Authenticate error = %v, want ErrLdapPermissionSyncFailed", err)
			}
			if bindCalls != 0 {
				t.Fatalf("user password bind ran after group lookup failed: %d binds", bindCalls)
			}
		})
	}
}

func TestLDAPRoleSyncIsMandatoryWhenProfileSyncIsDisabled(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_role_sync_disabled?mode=memory&cache=shared")

	admin := true
	user := &model.User{
		Username: "ldap-user",
		Email:    "old@example.test",
		IsAdmin:  &admin,
	}
	otherAdmin := &model.User{Username: "other-admin", IsAdmin: &admin}
	for _, row := range []*model.User{user, otherAdmin} {
		if err := DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	cfg := ldapAuthTestConfig()
	cfg.User.Sync = false
	cfg.User.AdminGroup = "CN=RustDesk Admins,OU=Groups,DC=example,DC=test"
	ldapService := NewLdapService(cfg, nil)
	mapped, err := ldapService.mapToLocalUserWithRole(&cfg, &LdapUser{
		Username:  "ldap-user",
		Email:     "new@example.test",
		FirstName: "New",
	}, false)
	if err != nil {
		t.Fatalf("map LDAP user: %v", err)
	}
	if mapped.IsAdmin == nil || *mapped.IsAdmin {
		t.Fatalf("returned user retained stale admin role: %+v", mapped.IsAdmin)
	}

	var stored model.User
	if err := DB.Where("username = ?", "ldap-user").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.IsAdmin == nil || *stored.IsAdmin {
		t.Fatalf("stored user retained stale admin role: %+v", stored.IsAdmin)
	}
	if stored.Email != "old@example.test" {
		t.Fatalf("profile was synchronized while profile sync is disabled: %q", stored.Email)
	}
}

func TestLDAPKeepsLocallyManagedAdminWhenNoAdminGroupIsConfigured(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_local_admin_compat?mode=memory&cache=shared")

	admin := true
	user := &model.User{Username: "local-admin", IsAdmin: &admin}
	if err := DB.Create(user).Error; err != nil {
		t.Fatal(err)
	}

	cfg := ldapAuthTestConfig()
	cfg.User.Sync = false
	ldapService := NewLdapService(cfg, nil)
	mapped, err := ldapService.mapToLocalUserWithRole(&cfg, &LdapUser{
		Username: "local-admin",
	}, false)
	if err != nil {
		t.Fatalf("map LDAP user: %v", err)
	}
	if mapped.IsAdmin == nil || !*mapped.IsAdmin {
		t.Fatalf("locally managed administrator role was unexpectedly removed: %+v", mapped.IsAdmin)
	}

	var stored model.User
	if err := DB.Where("username = ?", "local-admin").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.IsAdmin == nil || !*stored.IsAdmin {
		t.Fatalf("stored local administrator role was unexpectedly removed: %+v", stored.IsAdmin)
	}
}

func TestLDAPPermissionSyncFailureBlocksEmergencyLocalFallback(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_permission_fallback?mode=memory&cache=shared")

	password, err := utils.EncryptPassword("local-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	localAdmin := &model.User{
		Username: "alice",
		Password: password,
		IsAdmin:  &admin,
	}
	if err := DB.Create(localAdmin).Error; err != nil {
		t.Fatal(err)
	}

	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.User.AdminGroup = "CN=RustDesk Admins,OU=Groups,DC=example,DC=test"
	ldapService := newLDAPAuthTestService(
		cfg,
		func(request *ldap.SearchRequest) (*ldap.SearchResult, error) {
			if strings.Contains(request.Filter, "(uid=alice)") {
				return ldapAuthTestUserResult(), nil
			}
			return nil, errors.New("injected LDAP group search failure")
		},
		nil,
	)
	AllService.LdapService = ldapService

	user := (&UserService{}).InfoByUsernamePassword("alice", "local-password")
	if user == nil || user.Id != 0 {
		t.Fatalf("emergency local fallback bypassed LDAP permission-sync failure: %+v", user)
	}
}

func TestLDAPUserSyncFailureBlocksEmergencyLocalFallback(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_user_sync_fallback?mode=memory&cache=shared")

	password, err := utils.EncryptPassword("local-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	localAdmin := &model.User{
		Username: "alice",
		Password: password,
		Email:    "old@example.test",
		IsAdmin:  &admin,
	}
	otherAdmin := &model.User{Username: "other-admin", IsAdmin: &admin}
	for _, row := range []*model.User{localAdmin, otherAdmin} {
		if err := DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := DB.Exec(
		"CREATE TRIGGER fail_ldap_user_sync BEFORE UPDATE ON users " +
			"BEGIN SELECT RAISE(ABORT, 'injected LDAP user sync failure'); END;",
	).Error; err != nil {
		t.Fatal(err)
	}

	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.User.Sync = true
	ldapService := newLDAPAuthTestService(
		cfg,
		func(request *ldap.SearchRequest) (*ldap.SearchResult, error) {
			if strings.Contains(request.Filter, "(uid=alice)") {
				return ldapAuthTestUserResult(), nil
			}
			return &ldap.SearchResult{}, nil
		},
		nil,
	)
	AllService.LdapService = ldapService

	_, authErr := ldapService.Authenticate("alice", "local-password")
	if !errors.Is(authErr, ErrLdapUserSyncFailed) {
		t.Fatalf("Authenticate error = %v, want ErrLdapUserSyncFailed", authErr)
	}
	user := (&UserService{}).InfoByUsernamePassword("alice", "local-password")
	if user == nil || user.Id != 0 {
		t.Fatalf("emergency local fallback bypassed LDAP user-sync failure: %+v", user)
	}
}

func TestLDAPConfigurationTestFailsWhenGroupLookupFails(t *testing.T) {
	cfg := ldapAuthTestConfig()
	cfg.User.AdminGroup = "CN=RustDesk Admins,OU=Groups,DC=example,DC=test"
	ldapService := newLDAPAuthTestService(
		cfg,
		func(request *ldap.SearchRequest) (*ldap.SearchResult, error) {
			if strings.Contains(request.Filter, "(uid=alice)") {
				return ldapAuthTestUserResult(), nil
			}
			return nil, errors.New("injected LDAP group search failure")
		},
		nil,
	)

	result := ldapService.TestConfiguration(LdapTestRequest{
		Config:       editableLDAPConfig(cfg),
		TestUsername: "alice",
	})
	if result.Success {
		t.Fatal("LDAP configuration test passed despite a group lookup failure")
	}
	if len(result.Steps) == 0 || result.Steps[len(result.Steps)-1].Name != "group_access" {
		t.Fatalf("group lookup failure was not reported: %+v", result.Steps)
	}
	if result.Steps[len(result.Steps)-1].Success {
		t.Fatalf("group access step incorrectly succeeded: %+v", result.Steps)
	}
}

func TestEmergencyLocalAdminRequiresExplicitAllowlistAndAuditsAttempts(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_local_allowlist?mode=memory&cache=shared")
	password, err := utils.EncryptPassword("local-emergency-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	localAdmin := &model.User{
		Username:   "breakglass",
		Password:   password,
		AuthSource: model.AuthSourceLocal,
		IsAdmin:    &admin,
		Status:     model.COMMON_STATUS_ENABLE,
	}
	ordinaryAdmin := &model.User{
		Username:   "ordinary-admin",
		Password:   password,
		AuthSource: model.AuthSourceLocal,
		IsAdmin:    &admin,
		Status:     model.COMMON_STATUS_ENABLE,
	}
	for _, user := range []*model.User{localAdmin, ordinaryAdmin} {
		if err := DB.Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.EmergencyLocalAdminUsers = []string{"BreakGlass"}
	AllService.LdapService = newLDAPAuthTestService(cfg, func(*ldap.SearchRequest) (*ldap.SearchResult, error) {
		return nil, errors.Join(ErrLdapConnectFailed, errors.New("injected LDAP outage"))
	}, nil)
	us := &UserService{}
	meta := EmergencyAuthMetadata{ClientIP: "192.0.2.10", Client: model.LoginLogClientApp, Platform: "windows"}

	got := us.InfoByUsernamePassword("breakglass", "local-emergency-password", meta)
	if got.Id != localAdmin.Id {
		t.Fatalf("allowlisted emergency admin was not authenticated: %+v", got)
	}
	var success model.EmergencyAuthAudit
	if err := DB.Where("username = ?", "breakglass").First(&success).Error; err != nil {
		t.Fatal(err)
	}
	if success.Outcome != emergencyAuthOutcomeSuccess || success.Reason != "ldap_unavailable" ||
		success.UserId != localAdmin.Id || success.ClientIP != meta.ClientIP || success.Client != meta.Client {
		t.Fatalf("unexpected emergency success audit: %+v", success)
	}

	// A local administrator not listed in config must never use the fallback.
	if got := us.InfoByUsernamePassword("ordinary-admin", "local-emergency-password", meta); got.Id != 0 {
		t.Fatalf("non-allowlisted local administrator used emergency fallback: %+v", got)
	}
	var count int64
	if err := DB.Model(&model.EmergencyAuthAudit{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("audit count after non-allowlisted login = %d, err=%v", count, err)
	}
	var notAllowlisted model.EmergencyAuthAudit
	if err := DB.Where("reason = ?", "not_allowlisted").First(&notAllowlisted).Error; err != nil {
		t.Fatal(err)
	}
	if notAllowlisted.UserId != ordinaryAdmin.Id || notAllowlisted.Outcome != emergencyAuthOutcomeDenied {
		t.Fatalf("non-allowlisted admin attempt was not recorded: %+v", notAllowlisted)
	}

	// A wrong local password is denied and independently audited.
	if got := us.InfoByUsernamePassword("breakglass", "wrong-password", meta); got.Id != 0 {
		t.Fatalf("wrong emergency password was accepted: %+v", got)
	}
	var denied model.EmergencyAuthAudit
	if err := DB.Where("reason = ?", "local_password_rejected").First(&denied).Error; err != nil {
		t.Fatal(err)
	}
	if denied.Reason != "local_password_rejected" || denied.UserId != localAdmin.Id {
		t.Fatalf("unexpected emergency denial audit: %+v", denied)
	}
}

func TestEmergencyLocalAdminAuditFailureBlocksLogin(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_local_audit_failure?mode=memory&cache=shared")
	password, err := utils.EncryptPassword("local-emergency-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	localAdmin := &model.User{Username: "breakglass", Password: password, AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(localAdmin).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Exec("CREATE TRIGGER fail_emergency_audit BEFORE INSERT ON emergency_auth_audits BEGIN SELECT RAISE(ABORT, 'injected audit failure'); END;").Error; err != nil {
		t.Fatal(err)
	}
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.EmergencyLocalAdminUsers = []string{"breakglass"}
	AllService.LdapService = newLDAPAuthTestService(cfg, func(*ldap.SearchRequest) (*ldap.SearchResult, error) {
		return nil, errors.Join(ErrLdapConnectFailed, errors.New("injected LDAP outage"))
	}, nil)
	if got := (&UserService{}).InfoByUsernamePassword("breakglass", "local-emergency-password"); got.Id != 0 {
		t.Fatalf("emergency login succeeded without a durable audit record: %+v", got)
	}
}

func TestLDAPCannotClaimReservedEmergencyLocalUsername(t *testing.T) {
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.EmergencyLocalAdminUsers = []string{"breakglass"}
	bindCalls := 0
	ldapService := newLDAPAuthTestService(cfg, func(*ldap.SearchRequest) (*ldap.SearchResult, error) {
		return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry(
			"uid=breakglass,OU=Users,DC=example,DC=test",
			map[string][]string{"uid": {"breakglass"}},
		)}}, nil
	}, &bindCalls)
	_, err := ldapService.Authenticate("breakglass", "directory-password")
	if !errors.Is(err, ErrLdapEmergencyAccountReserved) {
		t.Fatalf("Authenticate error = %v, want reserved emergency username", err)
	}
	if bindCalls != 0 {
		t.Fatalf("reserved local emergency username reached LDAP password bind: %d", bindCalls)
	}
}

func TestEmergencyLocalAdminDoesNotFallbackOnGenericLDAPSearchError(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_generic_search_error?mode=memory&cache=shared")
	password, err := utils.EncryptPassword("local-emergency-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	localAdmin := &model.User{Username: "breakglass", Password: password, AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(localAdmin).Error; err != nil {
		t.Fatal(err)
	}
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.EmergencyLocalAdminUsers = []string{"breakglass"}
	AllService.LdapService = newLDAPAuthTestService(cfg, func(*ldap.SearchRequest) (*ldap.SearchResult, error) {
		return nil, errors.New("injected non-transport LDAP search/configuration error")
	}, nil)
	if got := (&UserService{}).InfoByUsernamePassword("breakglass", "local-emergency-password"); got.Id != 0 {
		t.Fatalf("generic LDAP search error incorrectly activated emergency fallback: %+v", got)
	}
	var audit model.EmergencyAuthAudit
	if err := DB.Where("reason = ?", "ldap_search_failed").First(&audit).Error; err != nil {
		t.Fatal(err)
	}
	if audit.Outcome != emergencyAuthOutcomeDenied {
		t.Fatalf("generic LDAP search error was not audited as denied: %+v", audit)
	}
}

func TestEmergencyLocalAdminDoesNotFallbackOnAmbiguousLDAPIdentity(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_ambiguous_directory_identity?mode=memory&cache=shared")
	password, err := utils.EncryptPassword("local-emergency-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	localAdmin := &model.User{Username: "breakglass", Password: password, AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(localAdmin).Error; err != nil {
		t.Fatal(err)
	}
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.EmergencyLocalAdminUsers = []string{"breakglass"}
	AllService.LdapService = newLDAPAuthTestService(cfg, func(*ldap.SearchRequest) (*ldap.SearchResult, error) {
		return &ldap.SearchResult{Entries: []*ldap.Entry{
			ldap.NewEntry("uid=breakglass,OU=One,DC=example,DC=test", map[string][]string{"uid": {"breakglass"}}),
			ldap.NewEntry("uid=breakglass,OU=Two,DC=example,DC=test", map[string][]string{"uid": {"breakglass"}}),
		}}, nil
	}, nil)
	if got := (&UserService{}).InfoByUsernamePassword("breakglass", "local-emergency-password"); got.Id != 0 {
		t.Fatalf("ambiguous LDAP identity incorrectly activated emergency fallback: %+v", got)
	}
	var audit model.EmergencyAuthAudit
	if err := DB.Where("reason = ?", "directory_identity_ambiguous").First(&audit).Error; err != nil {
		t.Fatal(err)
	}
	if audit.Outcome != emergencyAuthOutcomeDenied {
		t.Fatalf("ambiguous directory identity was not audited as denied: %+v", audit)
	}
}

func TestEmergencyLocalAdminMissingAccountIsDeniedAndAudited(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_missing_local_account?mode=memory&cache=shared")
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.EmergencyLocalAdminUsers = []string{"breakglass"}
	AllService.LdapService = newLDAPAuthTestService(cfg, func(*ldap.SearchRequest) (*ldap.SearchResult, error) {
		return &ldap.SearchResult{}, nil
	}, nil)
	if got := (&UserService{}).InfoByUsernamePassword("breakglass", "local-emergency-password"); got.Id != 0 {
		t.Fatalf("missing local emergency account was authenticated: %+v", got)
	}
	var audit model.EmergencyAuthAudit
	if err := DB.Where("reason = ?", "local_account_missing").First(&audit).Error; err != nil {
		t.Fatal(err)
	}
	if audit.Outcome != emergencyAuthOutcomeDenied || audit.UserId != 0 {
		t.Fatalf("missing emergency account attempt was not audited correctly: %+v", audit)
	}
}
