package utils

import (
	"strings"
	"testing"
)

// TestRandomStringProperties 回归 Issue #30 26：RandomString 用于生成初始
// 管理员凭证——长度/字符集必须正确、连续生成不得重复，且非正长度返回空串
// （调用方依赖空串检测生成失败，绝不返回截断值）。
func TestRandomStringProperties(t *testing.T) {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	seen := make(map[string]bool)
	for i := 0; i < 200; i++ {
		s := RandomString(20)
		if len(s) != 20 {
			t.Fatalf("length = %d, want 20", len(s))
		}
		for _, c := range s {
			if !strings.ContainsRune(charset, c) {
				t.Fatalf("character %q outside charset", c)
			}
		}
		if seen[s] {
			t.Fatal("RandomString produced a duplicate")
		}
		seen[s] = true
	}
	if RandomString(0) != "" || RandomString(-1) != "" {
		t.Fatal("non-positive length must return empty string")
	}
}
