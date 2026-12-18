package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// TestUserBindGroupUsersRequiresAdmin 回归 Issue #30 07：groupUsers 的
// 用户/群组目录 dump 是管理员操作，普通登录用户必须被 AdminPrivilege 拒绝。
func TestUserBindGroupUsersRequiresAdmin(t *testing.T) {
	setupRouterTestEnv(t, "file:router_group_users_nonadmin?mode=memory&cache=shared")
	if err := service.DB.AutoMigrate(&model.Group{}, &model.User{}); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	adg := engine.Group("/api/admin")
	isAdmin := false
	adg.Use(func(c *gin.Context) {
		c.Set("curUser", &model.User{IsAdmin: &isAdmin})
	})
	UserBind(adg)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/admin/user/groupUsers", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(w, req)

	var body response.Response
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid body %q: %v", w.Body.String(), err)
	}
	if body.Code != 403 {
		t.Fatalf("non-admin must be rejected (code 403), got code=%d body=%q", body.Code, w.Body.String())
	}
}

// TestUserBindGroupUsersAllowsAdminWithMinimalFields 验证管理员可访问
// groupUsers，且返回的用户投影不含 email/remark/avatar 等目录外字段。
func TestUserBindGroupUsersAllowsAdminWithMinimalFields(t *testing.T) {
	setupRouterTestEnv(t, "file:router_group_users_admin?mode=memory&cache=shared")
	if err := service.DB.AutoMigrate(&model.Group{}, &model.User{}); err != nil {
		t.Fatal(err)
	}
	if err := service.DB.Create(&model.User{
		Username: "alice",
		Email:    "alice@example.test",
		Remark:   "internal-note",
		Avatar:   "http://example.test/a.png",
	}).Error; err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	adg := engine.Group("/api/admin")
	isAdmin := true
	adg.Use(func(c *gin.Context) {
		c.Set("curUser", &model.User{IsAdmin: &isAdmin})
	})
	UserBind(adg)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/admin/user/groupUsers", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(w, req)

	var body struct {
		Code int `json:"code"`
		Data struct {
			Users []map[string]interface{} `json:"users"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid body %q: %v", w.Body.String(), err)
	}
	if body.Code != 0 {
		t.Fatalf("admin must be allowed (code 0), got code=%d body=%q", body.Code, w.Body.String())
	}
	if len(body.Data.Users) != 1 {
		t.Fatalf("directory dump rows = %d, want 1", len(body.Data.Users))
	}
	row := body.Data.Users[0]
	if row["username"] != "alice" {
		t.Fatalf("directory row lost username: %v", row)
	}
	for _, field := range []string{"email", "remark", "avatar"} {
		if _, ok := row[field]; ok {
			t.Fatalf("directory dump leaked %q field: %v", field, row)
		}
	}
}
