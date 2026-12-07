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
