package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
	"github.com/lejianwen/rustdesk-api/v2/model"
)

func TestLDAPSessionRevocation(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_session_revocation?mode=memory&cache=shared")
	cfg := ldapAuthTestConfig()
	cfg.User.EnableAttr = "userAccountControl"
	cfg.User.EnableAttrValue = "1"
	cfg.User.AdminGroup = "CN=Admins,DC=example,DC=test"
	cfg.User.AllowGroup = "CN=Users,DC=example,DC=test"
	admin := true
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLDAP, IsAdmin: &admin}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	mode := "admin"
	AllService.LdapService = newLDAPAuthTestService(cfg, func(req *ldap.SearchRequest) (*ldap.SearchResult, error) {
		if mode == "outage" {
			return nil, errors.New("test directory unavailable")
		}
		if strings.Contains(req.Filter, "(uid=alice)") {
			if mode == "missing" {
				return &ldap.SearchResult{}, nil
			}
			uac := "512"
			if mode == "disabled" {
				uac = "514"
			}
			var groups []string
			switch mode {
			case "admin", "disabled":
				groups = []string{cfg.User.AdminGroup, cfg.User.AllowGroup}
			case "demoted":
				groups = []string{cfg.User.AllowGroup}
			}
			return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry(
				"uid=alice,DC=example,DC=test",
				map[string][]string{"uid": {"alice"}, "userAccountControl": {uac}, "memberOf": groups},
			)}}, nil
		}
		return &ldap.SearchResult{}, nil
	}, nil)
	us := &UserService{}
	makeToken := func(value string) {
		t.Helper()
		if err := DB.Create(&model.UserToken{UserId: user.Id, Token: value, ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	count := func(want int64) {
		t.Helper()
		var n int64
		if err := DB.Model(&model.UserToken{}).Where("user_id = ?", user.Id).Count(&n).Error; err != nil || n != want {
			t.Fatalf("sessions = %d, want %d; err=%v", n, want, err)
		}
	}
	for _, test := range []struct {
		name string
		mode string
		sweep bool
		remaining int64
	}{
		{"valid", "admin", false, 1},
		{"temporary outage denies access", "outage", false, 1},
		{"disabled account", "disabled", false, 0},
		{"deleted account", "missing", true, 0},
		{"administrator demoted", "demoted", false, 0},
		{"removed from authorized groups", "removed", true, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := us.FlushToken(&user); err != nil {
				t.Fatal(err)
			}
			makeToken("sample-session")
			mode = test.mode
			if test.sweep {
				AllService.LdapService.reconcileSessions(context.Background())
			} else {
				got, _ := us.InfoByAccessToken("sample-session")
				if (got.Id != 0) != (mode == "admin") {
					t.Fatalf("session accepted=%v in mode %s", got.Id != 0, mode)
				}
			}
			count(test.remaining)
		})
	}
}

func TestLDAPSessionSourceBoundary(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_session_source_boundary?mode=memory&cache=shared")
	cfg := ldapAuthTestConfig()
	AllService.LdapService = newLDAPAuthTestService(cfg, nil, nil)
	us := &UserService{}
	for _, tc := range []struct {
		source string
		allowed bool
	}{
		{model.AuthSourceLocal, true},
		{model.AuthSourceOAuth, true},
		{"", false},
		{model.AuthSourceLDAP, false},
		{"invalid", false},
	} {
		u := model.User{Username: "test-" + tc.source, AuthSource: tc.source}
		if err := DB.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		ut, err := us.Login(&u, &model.LoginLog{UserId: u.Id})
		if (err == nil && ut != nil) != tc.allowed {
			t.Fatalf("source %q: token issued=%v, err=%v", tc.source, ut != nil, err)
		}
	}
}

func TestEmergencyAdminSessionsRevokeWhenAdminRoleOrSwitchIsRemoved(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_admin_session_revoke?mode=memory&cache=shared")
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.EmergencyLocalAdminUsers = []string{"breakglass"}
	AllService.LdapService = newLDAPAuthTestService(cfg, nil, nil)
	admin := true
	user := model.User{
		Username: "breakglass",
		AuthSource: model.AuthSourceLocal,
		IsAdmin: &admin,
		Status: model.COMMON_STATUS_ENABLE,
	}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	if err := SyncEmergencyAdminAccounts(); err != nil {
		t.Fatal(err)
	}
	addToken := func(token string) {
		t.Helper()
		if err := DB.Create(&model.UserToken{UserId: user.Id, Token: token, ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	assertRevoked := func(token string) {
		t.Helper()
		got, _ := us.InfoByAccessToken(token)
		if got.Id != 0 {
			t.Fatalf("emergency session %q remained valid: %+v", token, got)
		}
		var count int64
		if err := DB.Model(&model.UserToken{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("emergency sessions after revocation = %d, err=%v", count, err)
		}
	}

	addToken("before-demotion")
	if got, _ := us.InfoByAccessToken("before-demotion"); got.Id != user.Id {
		t.Fatalf("valid emergency session was rejected: %+v", got)
	}
	if err := DB.Model(&model.User{}).Where("id = ?", user.Id).Update("is_admin", false).Error; err != nil {
		t.Fatal(err)
	}
	assertRevoked("before-demotion")

	if err := DB.Model(&model.User{}).Where("id = ?", user.Id).Update("is_admin", true).Error; err != nil {
		t.Fatal(err)
	}
	addToken("before-switch-disable")
	cfg.EmergencyLocalAdmin = false
	AllService.LdapService = newLDAPAuthTestService(cfg, nil, nil)
	assertRevoked("before-switch-disable")
}

func TestEmergencyAdminMarkerSurvivesAllowlistRemovalAndRevokesSessions(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_admin_marker_persists?mode=memory&cache=shared")
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdmin = true
	cfg.EmergencyLocalAdminUsers = []string{"breakglass"}
	AllService.LdapService = newLDAPAuthTestService(cfg, nil, nil)
	admin := true
	user := model.User{Username: "breakglass", AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	if err := SyncEmergencyAdminAccounts(); err != nil {
		t.Fatal(err)
	}
	var marked model.User
	if err := DB.First(&marked, user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if !marked.IsEmergencyAdmin {
		t.Fatal("startup sync did not persist emergency account marker")
	}
	if err := DB.Create(&model.UserToken{UserId: user.Id, Token: "persisted-emergency-session", ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
		t.Fatal(err)
	}

	// Removing the deployment allowlist must not erase the durable marker.
	cfg.EmergencyLocalAdminUsers = nil
	AllService.LdapService = newLDAPAuthTestService(cfg, nil, nil)
	AllService.LdapService.reconcileEmergencySessions(context.Background())
	if got, _ := us.InfoByAccessToken("persisted-emergency-session"); got.Id != 0 {
		t.Fatalf("session survived emergency allowlist removal: %+v", got)
	}
	var count int64
	if err := DB.Model(&model.UserToken{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("sessions after allowlist removal = %d, err=%v", count, err)
	}
	if err := us.Delete(&marked); err == nil {
		t.Fatal("persistently reserved emergency account was deleted through the application")
	}
	if err := us.Update(&model.User{IdModel: model.IdModel{Id: user.Id}, Username: "renamed-emergency", IsAdmin: &admin}); err == nil {
		t.Fatal("persistently reserved emergency account was renamed through the application")
	}
	AllService.OauthService = &OauthService{}
	third := model.UserThird{UserId: user.Id, OauthUser: model.OauthUser{OpenId: "old-emergency-oauth"}, Op: "google"}
	if err := DB.Create(&third).Error; err != nil {
		t.Fatal(err)
	}
	if got := us.InfoByOauthId("google", "old-emergency-oauth"); got != nil {
		t.Fatalf("persistently reserved emergency account was still accessible through OAuth: %+v", got)
	}
	if err := AllService.OauthService.BindOauthUser(user.Id, &model.OauthUser{OpenId: "new-emergency-oauth"}, "google"); !errors.Is(err, ErrEmergencyAdminOAuthBinding) {
		t.Fatalf("OAuth binding after allowlist removal = %v, want ErrEmergencyAdminOAuthBinding", err)
	}
}
