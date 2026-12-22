package service

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/utils"
)

// TestLDAPSettingsRecoveryStateDistinguishesFirstRun 回归 Issue #30 08：
// 首次启动无保存配置属正常状态；已有配置损坏必须进入明确的安全恢复状态，
// 目录认证 fail closed，而不是静默降级到 config.yaml/环境变量基线。
func TestLDAPSettingsRecoveryStateDistinguishesFirstRun(t *testing.T) {
	key := "recovery-state-test-key-00000000001"

	// 首次启动：无保存配置文件 → 正常状态。
	t.Setenv(settingsPathEnvironment, filepath.Join(t.TempDir(), "absent-settings.json"))
	t.Setenv(settingsKeyEnvironment, key)
	cleanManager := newLDAPConfigManager(testLDAPConfig(), nil)
	if cleanManager.document().RecoveryActive {
		t.Fatal("recovery state was entered without a saved settings file")
	}
	cleanService := NewLdapService(testLDAPConfig(), nil)
	if cleanService.SettingsRecoveryActive() {
		t.Fatal("service reported recovery without a saved settings file")
	}

	// 已有配置损坏 → 明确的安全恢复状态。
	corruptPath := filepath.Join(t.TempDir(), "ldap-settings.json")
	if err := os.WriteFile(corruptPath, []byte("{corrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(settingsPathEnvironment, corruptPath)
	brokenManager := newLDAPConfigManager(testLDAPConfig(), nil)
	doc := brokenManager.document()
	if !doc.RecoveryActive || doc.LoadError == "" {
		t.Fatalf("corrupted settings did not enter recovery state: %+v", doc)
	}
	brokenService := NewLdapService(testLDAPConfig(), nil)
	if !brokenService.SettingsRecoveryActive() {
		t.Fatal("service did not report the recovery state")
	}
	if _, err := brokenService.Authenticate("alice", "password"); !errors.Is(err, ErrLdapSettingsRecoveryRequired) {
		t.Fatalf("Authenticate in recovery state = %v, want ErrLdapSettingsRecoveryRequired", err)
	}
	// 恢复状态下的保存/回滚仍被阻止（避免覆盖可恢复数据）。
	if _, err := brokenService.SaveSettings(LdapSaveRequest{Config: editableLDAPConfig(testLDAPConfig())}); err == nil {
		t.Fatal("save unexpectedly succeeded while settings are unreadable")
	}
	if _, err := brokenService.RollbackSettings(); err == nil {
		t.Fatal("rollback unexpectedly succeeded while settings are unreadable")
	}
	result := brokenService.TestConfiguration(LdapTestRequest{Config: editableLDAPConfig(testLDAPConfig())})
	if result.Success {
		t.Fatal("configuration test passed while settings are unreadable")
	}
	if len(result.Steps) == 0 || result.Steps[0].Name != "recovery" {
		t.Fatalf("recovery state was not reported in the test steps: %+v", result.Steps)
	}
}

// TestLDAPSettingsWrongKeyEntersRecoveryState 验证解密失败同样进入安全恢复
// 状态，目录查询 fail closed。
func TestLDAPSettingsWrongKeyEntersRecoveryState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ldap-settings.json")
	t.Setenv(settingsPathEnvironment, path)
	t.Setenv(settingsKeyEnvironment, "recovery-key-original-00000000001")
	manager := newLDAPConfigManager(testLDAPConfig(), nil)
	if _, err := manager.save(LdapSaveRequest{
		Config:       editableLDAPConfig(testLDAPConfig()),
		BindPassword: "saved-secret",
	}); err != nil {
		t.Fatal(err)
	}

	t.Setenv(settingsKeyEnvironment, "recovery-key-wrong-------0000000001")
	reloaded := newLDAPConfigManager(testLDAPConfig(), nil)
	if !reloaded.document().RecoveryActive {
		t.Fatal("wrong settings key did not enter the recovery state")
	}
	ldapService := NewLdapService(testLDAPConfig(), nil)
	if _, err := ldapService.GetUserInfoByUsernameLdap("alice"); !errors.Is(err, ErrLdapSettingsRecoveryRequired) {
		t.Fatalf("directory lookup in recovery state = %v, want ErrLdapSettingsRecoveryRequired", err)
	}
	if _, err := ldapService.GetUserInfoByEmailLocal("alice@example.com"); !errors.Is(err, ErrLdapSettingsRecoveryRequired) {
		t.Fatalf("email mapping in recovery state = %v, want ErrLdapSettingsRecoveryRequired", err)
	}
}

// TestEmergencyFallbackDeniedInRecoveryState 回归 Issue #30 08：安全恢复
// 状态下即使白名单应急账户也不允许本地回退（配置损坏不是目录中断），
// 拒绝必须写入独立审计。
func TestEmergencyFallbackDeniedInRecoveryState(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_recovery_emergency?mode=memory&cache=shared")
	path := filepath.Join(t.TempDir(), "ldap-settings.json")
	t.Setenv(settingsPathEnvironment, path)
	t.Setenv(settingsKeyEnvironment, "recovery-emergency-test-key-000001")
	if err := os.WriteFile(path, []byte("corrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := testLDAPConfig() // EmergencyLocalAdmin=true, allowlist=[breakglass]
	AllService.LdapService = NewLdapService(cfg, nil)
	if !AllService.LdapService.SettingsRecoveryActive() {
		t.Fatal("test setup did not enter the recovery state")
	}
	password, err := utils.EncryptPassword("local-emergency-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	if err := DB.Create(&model.User{
		Username:   "breakglass",
		Password:   password,
		AuthSource: model.AuthSourceLocal,
		IsAdmin:    &admin,
		Status:     model.COMMON_STATUS_ENABLE,
	}).Error; err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	if got := us.InfoByUsernamePassword("breakglass", "local-emergency-password"); got.Id != 0 {
		t.Fatalf("allowlisted emergency account fell back during settings recovery: %+v", got)
	}
	var audit model.EmergencyAuthAudit
	if err := DB.Where("reason = ?", "ldap_settings_recovery").First(&audit).Error; err != nil {
		t.Fatalf("recovery denial was not audited: %v", err)
	}
	if audit.Outcome != emergencyAuthOutcomeDenied || audit.Username != "breakglass" {
		t.Fatalf("unexpected recovery audit record: %+v", audit)
	}
	// 普通账户同样被拒绝，不会因配置损坏降级到本地密码认证。
	if got := us.InfoByUsernamePassword("alice", "whatever"); got.Id != 0 {
		t.Fatalf("ordinary account authenticated during settings recovery: %+v", got)
	}
}

// TestPasswordLoginDeniedInRecoveryWhenBaseLdapDisabled 回归 Issue #30 复审 P1-2：
// 基础配置关闭 LDAP（仅管理页保存配置启用）时，保存配置损坏进入安全恢复状态，
// 密码登录入口必须在 Enabled() 判断前 fail closed——不得静默降级到本地密码认证。
// 拒绝写入独立审计（reason=ldap_settings_recovery）。
func TestPasswordLoginDeniedInRecoveryWhenBaseLdapDisabled(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_recovery_base_disabled?mode=memory&cache=shared")
	cfg := testLDAPConfig()
	cfg.Enable = false // 基础配置（config.yaml）关闭 LDAP
	path := filepath.Join(t.TempDir(), "ldap-settings.json")
	t.Setenv(settingsPathEnvironment, path)
	t.Setenv(settingsKeyEnvironment, "recovery-base-disabled-key-001")
	if err := os.WriteFile(path, []byte("{corrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	AllService.LdapService = NewLdapService(cfg, nil)
	if !AllService.LdapService.SettingsRecoveryActive() {
		t.Fatal("test setup did not enter the recovery state")
	}
	if AllService.LdapService.Enabled() {
		t.Fatal("base config Enable=false must report LDAP disabled")
	}
	// 凭据完全正确的本地管理员：恢复状态下也不得经本地密码认证降级登录。
	password, err := utils.EncryptPassword("correct-local-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	if err := DB.Create(&model.User{
		Username:   "localadmin",
		Password:   password,
		AuthSource: model.AuthSourceLocal,
		IsAdmin:    &admin,
		Status:     model.COMMON_STATUS_ENABLE,
	}).Error; err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	if got := us.InfoByUsernamePassword("localadmin", "correct-local-password"); got.Id != 0 {
		t.Fatalf("password login downgraded to local auth during recovery: %+v", got)
	}
	var audit model.EmergencyAuthAudit
	if err := DB.Where("reason = ?", "ldap_settings_recovery").First(&audit).Error; err != nil {
		t.Fatalf("recovery denial was not audited: %v", err)
	}
	if audit.Outcome != emergencyAuthOutcomeDenied || audit.Username != "localadmin" {
		t.Fatalf("unexpected recovery audit record: %+v", audit)
	}
}

// TestPasswordLoginDeniedInRecoveryWhenBaseLdapDisabledWrongKey 回归复审 P1-2：
// 设置密钥错误同样进入安全恢复状态，基础配置关闭 LDAP 时密码登录入口一致 fail closed。
func TestPasswordLoginDeniedInRecoveryWhenBaseLdapDisabledWrongKey(t *testing.T) {
	setupLoginTestEnv(t, "file:ldap_recovery_base_wrongkey?mode=memory&cache=shared")
	cfg := testLDAPConfig()
	cfg.Enable = false
	path := filepath.Join(t.TempDir(), "ldap-settings.json")
	t.Setenv(settingsPathEnvironment, path)
	t.Setenv(settingsKeyEnvironment, "recovery-key-original-00000000001")
	mgr := newLDAPConfigManager(cfg, nil)
	if _, err := mgr.save(LdapSaveRequest{Config: editableLDAPConfig(cfg), BindPassword: "saved-secret"}); err != nil {
		t.Fatal(err)
	}
	// 重新加载时密钥不匹配 → 解密失败 → 恢复状态。
	t.Setenv(settingsKeyEnvironment, "recovery-key-wrong-------0000000001")
	AllService.LdapService = NewLdapService(cfg, nil)
	if !AllService.LdapService.SettingsRecoveryActive() {
		t.Fatal("wrong settings key did not enter the recovery state")
	}
	password, err := utils.EncryptPassword("correct-local-password")
	if err != nil {
		t.Fatal(err)
	}
	admin := true
	if err := DB.Create(&model.User{
		Username:   "localadmin2",
		Password:   password,
		AuthSource: model.AuthSourceLocal,
		IsAdmin:    &admin,
		Status:     model.COMMON_STATUS_ENABLE,
	}).Error; err != nil {
		t.Fatal(err)
	}
	us := &UserService{}
	if got := us.InfoByUsernamePassword("localadmin2", "correct-local-password"); got.Id != 0 {
		t.Fatalf("password login downgraded to local auth during recovery (wrong key): %+v", got)
	}
	var audit model.EmergencyAuthAudit
	if err := DB.Where("reason = ? AND username = ?", "ldap_settings_recovery", "localadmin2").First(&audit).Error; err != nil {
		t.Fatalf("recovery denial (wrong key) was not audited: %v", err)
	}
}
