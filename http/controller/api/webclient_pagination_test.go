package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// setupWebClientPaginationEnv 准备 /server-config 分页测试环境：
// 在安全测试环境之上补齐地址簿相关表。
func setupWebClientPaginationEnv(t *testing.T, dsn string) {
	t.Helper()
	setupSecurityTestEnv(t, dsn)
	if err := service.DB.AutoMigrate(&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}); err != nil {
		t.Fatal(err)
	}
}

func newServerConfigEngine(user *model.User) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/api/server-config", func(c *gin.Context) {
		c.Set("curUser", user)
		(&WebClient{}).ServerConfig(c)
	})
	return engine
}

func getServerConfig(t *testing.T, engine *gin.Engine) map[string]interface{} {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/server-config", nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("server-config returned %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Code int                    `json:"code"`
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != 0 {
		t.Fatalf("server-config failed: %s", w.Body.String())
	}
	return resp.Data
}

// TestServerConfigReturnsCompleteDataBeyondLegacyCap 回归 Issue #30 19：
// /server-config 不再在 1000 条处静默截断——超过旧上限的地址簿与设备
// 必须完整出现在载荷中。
func TestServerConfigReturnsCompleteDataBeyondLegacyCap(t *testing.T) {
	setupWebClientPaginationEnv(t, "file:webclient_pagination?mode=memory&cache=shared")
	user := model.User{Username: "large-account", AuthSource: model.AuthSourceLocal}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}

	const count = 1001 // 超过旧的固定 1000 条上限
	books := make([]*model.AddressBook, 0, count)
	for i := 0; i < count; i++ {
		books = append(books, &model.AddressBook{
			Id:           fmt.Sprintf("ab-%04d", i),
			UserId:       user.Id,
			CollectionId: 0,
			Username:     fmt.Sprintf("user-%04d", i),
			Hostname:     fmt.Sprintf("host-%04d", i),
			Platform:     "Windows",
		})
	}
	if err := service.DB.CreateInBatches(books, 500).Error; err != nil {
		t.Fatal(err)
	}
	devices := make([]*model.Peer, 0, count)
	for i := 0; i < count; i++ {
		devices = append(devices, &model.Peer{
			Id:     fmt.Sprintf("dev-%04d", i),
			UserId: user.Id,
			Os:     "Windows",
		})
	}
	if err := service.DB.CreateInBatches(devices, 500).Error; err != nil {
		t.Fatal(err)
	}

	data := getServerConfig(t, newServerConfigEngine(&user))
	peers, ok := data["peers"].(map[string]interface{})
	if !ok {
		t.Fatalf("peers payload missing: %+v", data)
	}
	// 1001 条地址簿 + 1001 台设备，全部必须出现（旧实现各截断到 1000）。
	if len(peers) != 2*count {
		t.Fatalf("server-config truncated data: got %d peers, want %d", len(peers), 2*count)
	}
	for _, key := range []string{"ab-1000", "dev-1000"} {
		if _, ok := peers[key]; !ok {
			t.Fatalf("entry beyond the legacy 1000 cap is missing: %s", key)
		}
	}
	booksPayload, ok := data["address_books"].([]interface{})
	if !ok || len(booksPayload) != 1 {
		t.Fatalf("unexpected address_books payload: %+v", data["address_books"])
	}
}

// TestServerConfigSmallAccountUnchanged 验证小账号行为不变（单页即完整）。
func TestServerConfigSmallAccountUnchanged(t *testing.T) {
	setupWebClientPaginationEnv(t, "file:webclient_small?mode=memory&cache=shared")
	user := model.User{Username: "small-account", AuthSource: model.AuthSourceLocal}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.DB.Create(&model.AddressBook{Id: "ab-small", UserId: user.Id, CollectionId: 0}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.DB.Create(&model.Peer{Id: "dev-small", UserId: user.Id}).Error; err != nil {
		t.Fatal(err)
	}
	data := getServerConfig(t, newServerConfigEngine(&user))
	peers, ok := data["peers"].(map[string]interface{})
	if !ok || len(peers) != 2 {
		t.Fatalf("unexpected peers payload: %+v", data["peers"])
	}
}
