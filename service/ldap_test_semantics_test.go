package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"
	"github.com/lejianwen/rustdesk-api/v2/config"
)

// TestLDAPConfigurationTestReportsDisabledAccount 回归 Issue #30 20：
// 目录中已禁用的账户在配置测试中必须明确报告为失败（account_status 步骤、
// AccountEnabled=false），与实际登录规则一致——旧实现会让禁用账户"通过"
// 测试却在登录时被拒绝。
func TestLDAPConfigurationTestReportsDisabledAccount(t *testing.T) {
	cfg := ldapAuthTestConfig()
	// 启用属性要求 uid=active；测试目录里的 alice 不满足 → 禁用。
	cfg.User.EnableAttr = "uid"
	cfg.User.EnableAttrValue = "active"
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

	result := ldapService.TestConfiguration(LdapTestRequest{
		Config:       editableLDAPConfig(cfg),
		TestUsername: "alice",
	})
	if result.Success {
		t.Fatal("disabled account passed the configuration test")
	}
	if result.AccountEnabled {
		t.Fatal("AccountEnabled must be false for a disabled directory account")
	}
	var statusStep *LdapTestStep
	for i := range result.Steps {
		if result.Steps[i].Name == "account_status" {
			statusStep = &result.Steps[i]
		}
	}
	if statusStep == nil {
		t.Fatalf("no account_status step reported: %+v", result.Steps)
	}
	if statusStep.Success || !strings.Contains(statusStep.Message, "disabled") {
		t.Fatalf("account_status step does not report the disabled account: %+v", statusStep)
	}
}

// TestLDAPConfigurationTestRejectsReservedEmergencyUsername 回归 Issue #30 20：
// 保留的应急本地管理员用户名在配置测试中必须被拒绝（实际登录同样拒绝）。
func TestLDAPConfigurationTestRejectsReservedEmergencyUsername(t *testing.T) {
	cfg := ldapAuthTestConfig()
	cfg.EmergencyLocalAdminUsers = []string{"breakglass"}
	ldapService := newLDAPAuthTestService(
		cfg,
		func(request *ldap.SearchRequest) (*ldap.SearchResult, error) {
			if strings.Contains(request.Filter, "(uid=breakglass)") {
				entry := ldap.NewEntry(
					"uid=breakglass,OU=Users,DC=example,DC=test",
					map[string][]string{"uid": {"breakglass"}},
				)
				return &ldap.SearchResult{Entries: []*ldap.Entry{entry}}, nil
			}
			return &ldap.SearchResult{}, nil
		},
		nil,
	)

	result := ldapService.TestConfiguration(LdapTestRequest{
		Config:       editableLDAPConfig(cfg),
		TestUsername: "breakglass",
	})
	if result.Success {
		t.Fatal("reserved emergency username passed the configuration test")
	}
	var reservedStep *LdapTestStep
	for i := range result.Steps {
		if result.Steps[i].Name == "reserved_account" {
			reservedStep = &result.Steps[i]
		}
	}
	if reservedStep == nil {
		t.Fatalf("no reserved_account step reported: %+v", result.Steps)
	}
	if reservedStep.Success || !strings.Contains(reservedStep.Message, "reserved") {
		t.Fatalf("reserved_account step does not explain the rejection: %+v", reservedStep)
	}
}

// TestLDAPConfigurationTestPasswordSemantics 回归 Issue #30 20：测试结果
// 必须明确密码是否被验证——未提供密码时 PasswordTested=false 且步骤说明
// 登录总会验证凭据；密码错误时 user_bind 步骤失败。
func TestLDAPConfigurationTestPasswordSemantics(t *testing.T) {
	t.Run("password omitted", func(t *testing.T) {
		cfg := ldapAuthTestConfig()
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
		result := ldapService.TestConfiguration(LdapTestRequest{
			Config:       editableLDAPConfig(cfg),
			TestUsername: "alice",
		})
		if !result.Success {
			t.Fatalf("configuration test failed without a password: %+v", result.Steps)
		}
		if result.PasswordTested {
			t.Fatal("PasswordTested must be false when no password is provided")
		}
		var bindStep *LdapTestStep
		for i := range result.Steps {
			if result.Steps[i].Name == "user_bind" {
				bindStep = &result.Steps[i]
			}
		}
		if bindStep == nil || !strings.Contains(bindStep.Message, "not provided") {
			t.Fatalf("user_bind step does not state the password was not verified: %+v", result.Steps)
		}
	})

	t.Run("wrong password", func(t *testing.T) {
		cfg := ldapAuthTestConfig()
		ldapService := NewLdapService(cfg, nil)
		ldapService.dialer = func(*config.Ldap) (ldapConnection, error) {
			return &ldapAuthTestConnection{
				searchFn: func(request *ldap.SearchRequest) (*ldap.SearchResult, error) {
					if strings.Contains(request.Filter, "(uid=alice)") {
						return ldapAuthTestUserResult(), nil
					}
					return &ldap.SearchResult{}, nil
				},
				bindErr: errors.New("invalid credentials"),
			}, nil
		}
		result := ldapService.TestConfiguration(LdapTestRequest{
			Config:       editableLDAPConfig(cfg),
			TestUsername: "alice",
			TestPassword: "wrong-password",
		})
		if result.Success {
			t.Fatal("wrong password passed the configuration test")
		}
		if result.PasswordTested {
			t.Fatal("PasswordTested must stay false when verification fails")
		}
		var bindStep *LdapTestStep
		for i := range result.Steps {
			if result.Steps[i].Name == "user_bind" {
				bindStep = &result.Steps[i]
			}
		}
		if bindStep == nil || bindStep.Success {
			t.Fatalf("user_bind step did not report the failed verification: %+v", result.Steps)
		}
	})
}
