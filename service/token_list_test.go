package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestTokenListMasksSessionCredentials 回归 Issue #30 06：管理端凭证列表
// 不得序列化完整会话凭证，只保留可区分的短后缀。
func TestTokenListMasksSessionCredentials(t *testing.T) {
	setupLoginTestEnv(t, "file:token_list_mask?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	secret := "deadbeefdeadbeefdeadbeefdeadbeef"
	if err := DB.Create(&model.UserToken{UserId: user.Id, Token: secret, ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
		t.Fatal(err)
	}
	res := (&UserService{}).TokenList(1, 10, nil)
	if len(res.UserTokens) != 1 {
		t.Fatalf("token list rows = %d, want 1", len(res.UserTokens))
	}
	if got := res.UserTokens[0].TokenMasked; got != "****beef" {
		t.Fatalf("masked token = %q, want ****beef", got)
	}
	body, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), secret) {
		t.Fatal("serialized token list leaked the full session credential")
	}
}

func TestMaskTokenEdgeCases(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"ab", "****"},
		{"abcd", "****"},
		{"abcdefgh", "****efgh"},
	} {
		if got := model.MaskToken(tc.in); got != tc.want {
			t.Fatalf("MaskToken(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
