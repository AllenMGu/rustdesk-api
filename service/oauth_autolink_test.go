package service

import (
	"errors"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/lib/lock"
	"github.com/lejianwen/rustdesk-api/v2/model"
)

// setupOAuthAutolinkEnv prepares the globals RegisterByOauth needs: an OAuth
// provider row, a disabled LDAP service, and the process lock.
func setupOAuthAutolinkEnv(t *testing.T, dsn string) {
	t.Helper()
	setupLoginTestEnv(t, dsn)
	// The shared login env pins one pooled connection; allow a second so an
	// open transaction and a lookup query can coexist without deadlocking.
	if sqlDB, err := DB.DB(); err == nil {
		sqlDB.SetMaxOpenConns(2)
	}
	if err := DB.AutoMigrate(&model.Oauth{}); err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Oauth{Op: "google", OauthType: model.OauthTypeOidc}).Error; err != nil {
		t.Fatal(err)
	}
	AllService.OauthService = &OauthService{}
	AllService.LdapService = NewLdapService(config.Ldap{}, nil)
	prevLock := Lock
	Lock = lock.NewLocal()
	t.Cleanup(func() { Lock = prevLock })
}

func countLinks(t *testing.T, userId uint) int64 {
	t.Helper()
	var n int64
	if err := DB.Model(&model.UserThird{}).Where("user_id = ?", userId).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// TestOAuthAutoLinkRequiresVerifiedEmail 回归 Issue #30 04：未验证的提供者
// 邮箱不能把既有本地账号自动关联给 OAuth 身份；此时必须走全新注册。
func TestOAuthAutoLinkRequiresVerifiedEmail(t *testing.T) {
	setupOAuthAutolinkEnv(t, "file:oauth_autolink_unverified?mode=memory&cache=shared")
	existing := model.User{Username: "alice", AuthSource: model.AuthSourceLocal, Email: "alice@example.test"}
	if err := DB.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	oauthUser := &model.OauthUser{OpenId: "sub-unverified", Username: "alice", Email: "alice@example.test", VerifiedEmail: false}
	err, user := (&UserService{}).RegisterByOauth(oauthUser, "google")
	if err != nil {
		t.Fatalf("RegisterByOauth failed: %v", err)
	}
	if user.Id == existing.Id {
		t.Fatal("unverified email auto-linked the existing local account")
	}
	if n := countLinks(t, existing.Id); n != 0 {
		t.Fatalf("existing account gained %d OAuth links despite unverified email", n)
	}
	if n := countLinks(t, user.Id); n != 1 {
		t.Fatalf("new account should own exactly one OAuth link, got %d", n)
	}
}

// TestOAuthAutoLinkVerifiedEmailLinksLocalAccount 验证邮箱 + 普通本地账号
// 的既有自动关联行为保持不变。
func TestOAuthAutoLinkVerifiedEmailLinksLocalAccount(t *testing.T) {
	setupOAuthAutolinkEnv(t, "file:oauth_autolink_verified?mode=memory&cache=shared")
	existing := model.User{Username: "bob", AuthSource: model.AuthSourceLocal, Email: "bob@example.test"}
	if err := DB.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}
	oauthUser := &model.OauthUser{OpenId: "sub-verified", Username: "bob", Email: "bob@example.test", VerifiedEmail: true}
	err, user := (&UserService{}).RegisterByOauth(oauthUser, "google")
	if err != nil {
		t.Fatalf("RegisterByOauth failed: %v", err)
	}
	if user.Id != existing.Id {
		t.Fatalf("verified email did not link the existing account: got %d want %d", user.Id, existing.Id)
	}
	if n := countLinks(t, existing.Id); n != 1 {
		t.Fatalf("verified auto-link created %d links, want 1", n)
	}
}

// TestOAuthAutoLinkRestrictedForAdminAndLDAPAccounts 回归 Issue #30 04：
// 即使邮箱已验证，管理员账号与目录管理账号也不允许被 OAuth 自动关联。
func TestOAuthAutoLinkRestrictedForAdminAndLDAPAccounts(t *testing.T) {
	setupOAuthAutolinkEnv(t, "file:oauth_autolink_restricted?mode=memory&cache=shared")
	admin := true
	adminUser := model.User{Username: "root", AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Email: "root@example.test"}
	if err := DB.Create(&adminUser).Error; err != nil {
		t.Fatal(err)
	}
	ldapUser := model.User{Username: "dir-user", AuthSource: model.AuthSourceLDAP, Email: "dir@example.test"}
	if err := DB.Create(&ldapUser).Error; err != nil {
		t.Fatal(err)
	}
	us := &UserService{}

	err, _ := us.RegisterByOauth(&model.OauthUser{OpenId: "sub-admin", Username: "root", Email: "root@example.test", VerifiedEmail: true}, "google")
	if !errors.Is(err, ErrOauthAdminAutoLinkRestricted) {
		t.Fatalf("admin auto-link error = %v, want ErrOauthAdminAutoLinkRestricted", err)
	}
	if n := countLinks(t, adminUser.Id); n != 0 {
		t.Fatal("admin account was auto-linked despite the restriction")
	}

	err, _ = us.RegisterByOauth(&model.OauthUser{OpenId: "sub-dir", Username: "dir-user", Email: "dir@example.test", VerifiedEmail: true}, "google")
	if !errors.Is(err, ErrOauthLDAPAutoLinkRestricted) {
		t.Fatalf("LDAP-managed auto-link error = %v, want ErrOauthLDAPAutoLinkRestricted", err)
	}
	if n := countLinks(t, ldapUser.Id); n != 0 {
		t.Fatal("directory-managed account was auto-linked despite the restriction")
	}
}
