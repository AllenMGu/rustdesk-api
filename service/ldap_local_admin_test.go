package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestLDAPLocalAdminNotRejectedByProfileSync 回归 Issue #30 复审 3d77c1f8 #25：
// 由本地授予管理员权限的 LDAP 账户（非经管理员组、无 ldap_admin_managed 标记），
// 在未配置管理员组时，开启资料同步不得仅因"目录返回非管理员、与本地角色不一致"
// 就撤销会话/拒绝登录——角色判断只由管理员组驱动（与 ldap.go 映射路径一致，
// finding 25）。同时保留"目录授权来源（管理员组）失效"（ldap_admin_managed 标记）
// 的 fail-closed 拒绝。
func TestLDAPLocalAdminNotRejectedByProfileSync(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_local_admin_sync?mode=memory&cache=shared")
	admin := true
	// 本地授予的 LDAP 管理员：无 ldap_admin_managed 标记。
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLDAP, IsAdmin: &admin, LdapAdminManaged: false}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// 目录始终返回 alice（启用；未配置管理员组 → 目录判定非管理员）。
	search := func(req *ldap.SearchRequest) (*ldap.SearchResult, error) {
		if strings.Contains(req.Filter, "(uid=alice)") {
			return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry(
				"uid=alice,DC=example,DC=test",
				map[string][]string{"uid": {"alice"}},
			)}}, nil
		}
		return &ldap.SearchResult{}, nil
	}
	us := &UserService{}
	addToken := func(token string) {
		t.Helper()
		if err := DB.Create(&model.UserToken{UserId: user.Id, Token: token, ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 未配置管理员组。测试资料同步开关的两种状态：会话与登录均应保留。
	for _, sync := range []bool{true, false} {
		cfg := ldapAuthTestConfig()
		cfg.User.Sync = sync
		AllService.LdapService = newLDAPAuthTestService(cfg, search, nil)
		token := fmt.Sprintf("local-admin-session-%t", sync)
		addToken(token)
		if got, _ := us.InfoByAccessToken(token); got.Id != user.Id {
			t.Fatalf("Sync=%t: session of a locally-promoted LDAP admin was rejected (want accepted)", sync)
		}
		if _, err := us.Login(&user, &model.LoginLog{UserId: user.Id}); err != nil {
			t.Fatalf("Sync=%t: login rejected for a locally-promoted LDAP admin: %v", sync, err)
		}
	}
	// fail-closed 保留：一旦被标记为目录授权（ldap_admin_managed），在未配置
	// 管理员组时会话必须被拒绝（目录无法再验证该角色）。
	if err := DB.Model(&model.User{}).Where("id = ?", user.Id).Update("ldap_admin_managed", true).Error; err != nil {
		t.Fatal(err)
	}
	cfg := ldapAuthTestConfig()
	cfg.User.Sync = true
	AllService.LdapService = newLDAPAuthTestService(cfg, search, nil)
	addToken("managed-session")
	if got, _ := us.InfoByAccessToken("managed-session"); got.Id != 0 {
		t.Fatal("directory-authorized admin session must be denied when the admin group is absent (fail closed)")
	}
}
