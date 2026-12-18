package service

import (
	"crypto/tls"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/config"
)

// TestLDAPTlsVerifyOptionalDefault 回归 Issue #30 09：TLS 传输本身保持可选
// （由 ldap:// / ldaps:// 协议头显式选择，不强制）；使用 TLS 时证书校验默认
// 开启，显式 false 保留为自签/测试环境的兼容 opt-out。
func TestLDAPTlsVerifyOptionalDefault(t *testing.T) {
	ldapService := NewLdapService(testLDAPConfig(), nil)
	parsed, err := url.Parse("ldaps://ldap.example.com:636")
	if err != nil {
		t.Fatal(err)
	}

	// 未配置 → 默认校验证书。
	tlsConfig, err := ldapService.tlsConfig(&config.Ldap{}, parsed)
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig.InsecureSkipVerify {
		t.Fatal("unset tls-verify must default to certificate verification")
	}
	if tlsConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("TLS minimum version = %d, want TLS 1.2", tlsConfig.MinVersion)
	}

	// 显式 false → 跳过校验（兼容 opt-out）。
	off := false
	tlsConfig, err = ldapService.tlsConfig(&config.Ldap{TlsVerify: &off}, parsed)
	if err != nil {
		t.Fatal(err)
	}
	if !tlsConfig.InsecureSkipVerify {
		t.Fatal("explicit tls-verify=false must skip verification")
	}

	// 显式 true → 校验。
	on := true
	tlsConfig, err = ldapService.tlsConfig(&config.Ldap{TlsVerify: &on}, parsed)
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig.InsecureSkipVerify {
		t.Fatal("explicit tls-verify=true must verify")
	}
}

// TestLDAPSettingsTLSVerifyRoundTrip 验证三态设置经保存/重载后保持一致：
// 显式 false 保持 false；未配置保持未配置（解析为默认校验）。
func TestLDAPSettingsTLSVerifyRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ldap-settings.json")
	t.Setenv(settingsPathEnvironment, path)
	t.Setenv(settingsKeyEnvironment, "tls-verify-roundtrip-test-key-001")
	manager := newLDAPConfigManager(testLDAPConfig(), nil)

	off := false
	editable := editableLDAPConfig(testLDAPConfig())
	editable.TLSVerify = &off
	if _, err := manager.save(LdapSaveRequest{Config: editable}); err != nil {
		t.Fatal(err)
	}
	reloaded := newLDAPConfigManager(testLDAPConfig(), nil)
	if saved := reloaded.config().TlsVerify; saved == nil || *saved {
		t.Fatalf("explicit false was not preserved: %+v", saved)
	}

	// 未配置保持未配置 → 默认校验生效。
	editableUnset := editableLDAPConfig(testLDAPConfig())
	editableUnset.TLSVerify = nil
	if _, err := reloaded.save(LdapSaveRequest{Config: editableUnset}); err != nil {
		t.Fatal(err)
	}
	second := newLDAPConfigManager(testLDAPConfig(), nil)
	effective := second.config()
	if effective.TlsVerify != nil {
		t.Fatal("unset tls-verify must stay unset so the safe default applies")
	}
	if !ldapTlsVerifyEnabled(effective) {
		t.Fatal("unset tls-verify must resolve to certificate verification")
	}
}
