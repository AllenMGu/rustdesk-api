package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// configCheckScript 返回 S6 预检查脚本的绝对路径（Issue #30 finding 31）。
func configCheckScript(t *testing.T) string {
	t.Helper()
	script, err := filepath.Abs(filepath.Join(
		"..", "docker", "full-s6-common", "rootfs", "etc", "s6-overlay",
		"s6-rc.d", "config-check", "up.real",
	))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); err != nil {
		t.Skipf("config-check script not available: %v", err)
	}
	return script
}

// TestConfigCheckJWTKeyStrength 回归 Issue #30 31：S6 预检查必须强制执行
// JWT key 强度——MUST_LOGIN=Y 缺 key 拒绝、短 key 拒绝、重复字符拒绝、
// 占位符值拒绝；合法强 key 通过。
func TestConfigCheckJWTKeyStrength(t *testing.T) {
	script := configCheckScript(t)
	cases := []struct {
		name      string
		mustLogin string
		key       string
		wantExit  int
	}{
		{"no key without MUST_LOGIN passes", "N", "", 0},
		{"missing key with MUST_LOGIN fails", "Y", "", 1},
		{"short key fails", "Y", "short123short456short", 1},
		{"32-char key passes", "Y", "0123456789abcdef0123456789abcdef", 0},
		{"repeated-character key fails", "Y", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1},
		{"numeric placeholder fails", "Y", "12345678901234567890123456789012", 1},
		{"weak key without MUST_LOGIN still fails", "N", "weakkey123", 1},
		{"hex-64 key passes", "Y", "a5d6f7e8901234567890123456789abcdef0123456789abcdef0123456789ab", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("sh", script)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "MUST_LOGIN=" + tc.mustLogin}
			if tc.key != "" {
				cmd.Env = append(cmd.Env, "RUSTDESK_API_JWT_KEY="+tc.key)
			}
			err := cmd.Run()
			exitCode := 0
			if exitErr, ok := err.(*exec.ExitError); ok {
				exitCode = exitErr.ExitCode()
			} else if err != nil {
				t.Fatalf("failed to run script: %v", err)
			}
			if exitCode != tc.wantExit {
				t.Fatalf("exit = %d, want %d", exitCode, tc.wantExit)
			}
		})
	}
}

// TestConfigCheckWarnsOnFileOnlyJWTKey 回归 Issue #30 31：key 只写在配置
// 文件而未导出到环境时（hbbs 只读环境），预检查发出一致性告警但不失败
// （MUST_LOGIN=N 时 JWT 非必需）。
func TestConfigCheckWarnsOnFileOnlyJWTKey(t *testing.T) {
	script := configCheckScript(t)
	dir := t.TempDir()
	confDir := filepath.Join(dir, "conf")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "jwt:\n  key: \"yaml-only-key\"\n  expire-duration: 168h\n"
	if err := os.WriteFile(filepath.Join(confDir, "config.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "MUST_LOGIN=N"}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("file-only key should warn, not fail: %v (%s)", err, output)
	}
	if !strings.Contains(string(output), "WARNING") {
		t.Fatalf("expected a consistency warning, got: %s", output)
	}
}
