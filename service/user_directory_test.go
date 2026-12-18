package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestUserListProjectsMinimalDTO 回归 Issue #30 07：用户目录列表只投影
// 最少字段，email/remark/avatar 不出现在列表响应中（Detail 仍可用于编辑）。
func TestUserListProjectsMinimalDTO(t *testing.T) {
	setupLoginTestEnv(t, "file:user_list_min?mode=memory&cache=shared")
	if err := DB.Create(&model.User{
		Username:   "alice",
		Email:      "alice@example.test",
		Remark:     "internal-note",
		Avatar:     "http://example.test/a.png",
		Nickname:   "Alice",
		AuthSource: model.AuthSourceLocal,
	}).Error; err != nil {
		t.Fatal(err)
	}
	res := (&UserService{}).ListDTO(1, 10, nil)
	if len(res.Users) != 1 {
		t.Fatalf("list rows = %d, want 1", len(res.Users))
	}
	if res.Users[0].Username != "alice" || res.Users[0].Nickname != "Alice" {
		t.Fatalf("directory projection lost identity fields: %+v", res.Users[0])
	}
	body, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"alice@example.test", "internal-note", "http://example.test/a.png"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("user list leaked %q: %s", leak, string(body))
		}
	}
}
