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
