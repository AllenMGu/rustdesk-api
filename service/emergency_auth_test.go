package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/model"
)

func TestListEmergencyAuthAuditsIsFilteredAndBounded(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_audit_list?mode=memory&cache=shared")
	for _, row := range []model.EmergencyAuthAudit{
		{Username: "breakglass", Outcome: emergencyAuthOutcomeSuccess, Reason: "ldap_unavailable"},
		{Username: "breakglass", Outcome: emergencyAuthOutcomeDenied, Reason: "local_password_rejected"},
		{Username: "other", Outcome: emergencyAuthOutcomeDenied, Reason: "local_account_not_admin"},
	} {
		if err := DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	result, err := ListEmergencyAuthAudits(1, 1000, "breakglass", emergencyAuthOutcomeDenied)
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 1 || len(result.Audits) != 1 || result.Audits[0].Reason != "local_password_rejected" {
		t.Fatalf("unexpected filtered audit result: %+v", result)
	}
	if result.PageSize != 100 {
		t.Fatalf("page size was not capped: %d", result.PageSize)
	}
	if _, err := ListEmergencyAuthAudits(1, 20, "", "unknown"); err == nil {
		t.Fatal("invalid audit outcome was accepted")
	}
}

func TestEmergencyUsernameCannotBeReusedByLocalOrOAuthAccounts(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_username_reserved?mode=memory&cache=shared")
	cfg := config.Ldap{EmergencyLocalAdmin: true, EmergencyLocalAdminUsers: []string{"breakglass"}}
	AllService.LdapService = NewLdapService(cfg, nil)
	AllService.OauthService = &OauthService{}
	admin := true
	user := model.User{Username: "breakglass", AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if !(&UserService{}).IsUsernameExists("breakglass") {
		t.Fatal("reserved emergency username was not treated as occupied")
	}
	if err := (&UserService{}).Create(&model.User{Username: "breakglass"}); err == nil {
		t.Fatal("local account creation reused the reserved emergency username")
	}
	third := model.UserThird{UserId: user.Id, OauthUser: model.OauthUser{OpenId: "oauth-subject"}, Op: "google"}
	if err := DB.Create(&third).Error; err != nil {
		t.Fatal(err)
	}
	if got := (&UserService{}).InfoByOauthId("google", "oauth-subject"); got != nil {
		t.Fatalf("OAuth login returned the emergency account: %+v", got)
	}
	if err := AllService.OauthService.BindOauthUser(user.Id, &model.OauthUser{OpenId: "another-subject"}, "google"); !errors.Is(err, ErrEmergencyAdminOAuthBinding) {
		t.Fatalf("OAuth binding error = %v, want ErrEmergencyAdminOAuthBinding", err)
	}
}

func TestEmergencyAccountUsernameCannotBeRenamedWithNormalizedVariants(t *testing.T) {
	setupLoginTestEnv(t, "file:emergency_rename_guard?mode=memory&cache=shared")
	cfg := config.Ldap{EmergencyLocalAdmin: true, EmergencyLocalAdminUsers: []string{"breakglass-admin"}}
	AllService.LdapService = NewLdapService(cfg, nil)
	admin := true
	user := model.User{
		Username:         "breakglass-admin",
		AuthSource:       model.AuthSourceLocal,
		IsAdmin:          &admin,
		Status:           model.COMMON_STATUS_ENABLE,
		IsEmergencyAdmin: true,
	}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	// Space smuggling: formatUsername would normalize "break glass-admin" to
	// the stored name and previously let Updates() persist the raw variant.
	for _, variant := range []string{"break glass-admin", "BREAKGLASS-ADMIN", "breakglassadmin", "other"} {
		err := us.Update(&model.User{IdModel: model.IdModel{Id: user.Id}, Username: variant, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE, Nickname: "changed"})
		if err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("emergency account rename to %q: err = %v, want reserved-name rejection", variant, err)
		}
	}
	var stored model.User
	if err := DB.First(&stored, user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Username != "breakglass-admin" {
		t.Fatalf("stored username changed to %q", stored.Username)
	}
	// An edit that keeps the exact username must still succeed.
	if err := us.Update(&model.User{IdModel: model.IdModel{Id: user.Id}, Username: "breakglass-admin", IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE, Nickname: "renamed-ok"}); err != nil {
		t.Fatalf("same-username edit was rejected: %v", err)
	}
	if err := DB.First(&stored, user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Nickname != "renamed-ok" {
		t.Fatalf("nickname update did not persist: %q", stored.Nickname)
	}
}
