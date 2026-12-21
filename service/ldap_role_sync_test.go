package service

import (
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestLDAPProfileSwitchDoesNotDemoteLocalAdmin 回归 Issue #30 25：角色同步
// 只由 admin-group 配置驱动，绝不由资料同步开关驱动。旧实现的
// `managedRole || cfg.User.Sync` 耦合导致：未配置 admin group 且 Sync=true
// 时，每次 LDAP 登录都会把本地晋升的管理员降为非管理员。现在资料开关打开
// 也不得降权，且资料同步（email/nickname）仍按开关工作。
func TestLDAPProfileSwitchDoesNotDemoteLocalAdmin(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_role_decouple?mode=memory&cache=shared")
	admin := true
	user := &model.User{Username: "local-admin", IsAdmin: &admin, Email: "old@example.test"}
	if err := DB.Create(user).Error; err != nil {
		t.Fatal(err)
	}

	cfg := ldapAuthTestConfig()
	cfg.User.Sync = true // 资料开关打开；未配置 admin group
	ldapService := NewLdapService(cfg, nil)

	mapped, err := ldapService.mapToLocalUserWithRole(&cfg, &LdapUser{
		Username:  "local-admin",
		Email:     "new@example.test",
		FirstName: "Local",
		LastName:  "Admin",
	}, false)
	if err != nil {
		t.Fatalf("map LDAP user: %v", err)
	}
	if mapped.IsAdmin == nil || !*mapped.IsAdmin {
		t.Fatalf("profile switch demoted the locally managed admin: %+v", mapped.IsAdmin)
	}

	var stored model.User
	if err := DB.Where("username = ?", "local-admin").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.IsAdmin == nil || !*stored.IsAdmin {
		t.Fatalf("stored user was demoted by the profile switch: %+v", stored.IsAdmin)
	}
	// 资料同步仍按开关工作（与角色同步解耦）。
	if stored.Email != "new@example.test" {
		t.Fatalf("profile sync did not follow the switch: %q", stored.Email)
	}
	if stored.Nickname != "Local Admin" {
		t.Fatalf("nickname not synced: %q", stored.Nickname)
	}
}

// TestLDAPRoleSyncFollowsAdminGroupWithProfileSyncOff 回归 Issue #30 25：
// 配置了 admin group 时，角色同步在每个登录都生效——即使资料同步关闭。
// 资料开关既不能开启也不能关闭权限同步。
func TestLDAPRoleSyncFollowsAdminGroupWithProfileSyncOff(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_role_admin_group?mode=memory&cache=shared")
	user := &model.User{Username: "ldap-user"} // 非管理员
	if err := DB.Create(user).Error; err != nil {
		t.Fatal(err)
	}

	cfg := ldapAuthTestConfig()
	cfg.User.Sync = false // 资料同步关闭
	cfg.User.AdminGroup = "CN=RustDesk Admins,OU=Groups,DC=example,DC=test"
	ldapService := NewLdapService(cfg, nil)

	// 目录授予管理员角色（isAdmin=true）→ 必须同步晋升，不受 Sync=false 影响。
	mapped, err := ldapService.mapToLocalUserWithRole(&cfg, &LdapUser{
		Username: "ldap-user",
		Email:    "ldap@example.test",
	}, true)
	if err != nil {
		t.Fatalf("map LDAP user: %v", err)
	}
	if mapped.IsAdmin == nil || !*mapped.IsAdmin {
		t.Fatalf("directory-granted role was not synchronized with profile sync off: %+v", mapped.IsAdmin)
	}
	var stored model.User
	if err := DB.Where("username = ?", "ldap-user").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.IsAdmin == nil || !*stored.IsAdmin {
		t.Fatalf("stored role was not promoted: %+v", stored.IsAdmin)
	}
	if !stored.LdapAdminManaged {
		t.Fatal("role-origin marker not recorded for directory-granted role")
	}
	// 资料开关关闭 → 资料不得被覆盖。
	if stored.Email != "" {
		t.Fatalf("profile was synchronized while profile sync is disabled: %q", stored.Email)
	}
}
