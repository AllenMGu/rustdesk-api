package api

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/lib/jwt"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// setupOauthQueryEnv 在 setupSecurityTestEnv 之上补齐 auth-query 控制器
// 所需的 service 级依赖（JWT、Config、Logger、OauthService）。
func setupOauthQueryEnv(t *testing.T, dsn string) {
	t.Helper()
	setupSecurityTestEnv(t, dsn)
	oldJwt, oldConfig, oldLogger := service.Jwt, service.Config, service.Logger
	service.Jwt = &jwt.Jwt{} // 空 Key → crypto/rand 不透明 token
	service.Config = &global.Config
	service.Logger = global.Logger
	service.AllService.OauthService = &service.OauthService{}
	t.Cleanup(func() {
		service.Jwt, service.Config, service.Logger = oldJwt, oldConfig, oldLogger
	})
}

func newOauthQueryEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/api/oidc/auth-query", (&Oauth{}).OidcAuthQuery)
	return engine
}

func getOauthQuery(t *testing.T, engine *gin.Engine, code string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/oidc/auth-query?code="+code, nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

// TestOauthQueryRejectsBindState 回归 Issue #30 10：绑定（bind）状态即使
// 已带 UserId，也绝不能在公开 auth-query 端点换取会话；状态被丢弃。
func TestOauthQueryRejectsBindState(t *testing.T) {
	setupOauthQueryEnv(t, "file:oauth_query_bind_state?mode=memory&cache=shared")

	user := model.User{Username: "bind-target", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	const key = "bind-state-query-1"
	service.AllService.OauthService.SetOauthCache(key, &service.OauthCacheItem{
		Action: service.OauthActionTypeBind,
		Op:     "google",
		UserId: user.Id,
	}, 5*60)
	t.Cleanup(func() { service.AllService.OauthService.DeleteOauthCache(key) })

	engine := newOauthQueryEngine()
	getOauthQuery(t, engine, key)

	var tokens int64
	if err := service.DB.Model(&model.UserToken{}).Where("user_id = ?", user.Id).Count(&tokens).Error; err != nil {
		t.Fatal(err)
	}
	if tokens != 0 {
		t.Fatal("bind state produced a session via the public auth-query endpoint")
	}
	if service.AllService.OauthService.GetOauthCache(key) != nil {
		t.Fatal("misused bind state was not discarded")
	}
}

// TestOauthQueryConsumesLoginStateOnce 回归 Issue #30 10：已完成的登录
// 状态被原子消费——并发轮询恰好创建一个会话，状态随后消失。
func TestOauthQueryConsumesLoginStateOnce(t *testing.T) {
	setupOauthQueryEnv(t, "file:oauth_query_login_once?mode=memory&cache=shared")

	user := model.User{Username: "poller", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	const key = "login-state-query-1"
	service.AllService.OauthService.SetOauthCache(key, &service.OauthCacheItem{
		Action:     service.OauthActionTypeLogin,
		Op:         "google",
		UserId:     user.Id,
		Id:         "device-1",
		Uuid:       "uuid-1",
		DeviceType: "web",
		DeviceOs:   "linux",
	}, 5*60)
	t.Cleanup(func() { service.AllService.OauthService.DeleteOauthCache(key) })

	engine := newOauthQueryEngine()
	const racers = 8
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			getOauthQuery(t, engine, key)
		}()
	}
	wg.Wait()

	var tokens int64
	if err := service.DB.Model(&model.UserToken{}).Where("user_id = ?", user.Id).Count(&tokens).Error; err != nil {
		t.Fatal(err)
	}
	if tokens != 1 {
		t.Fatalf("concurrent polls minted %d sessions from one authorization, want 1", tokens)
	}
	if service.AllService.OauthService.GetOauthCache(key) != nil {
		t.Fatal("login state survived consumption")
	}
}

// TestOauthQueryWaitsForBindPendingState 回归 Issue #30 复审 P1-3：
// bind_pending 是暂停等待管理员绑定的登录——公开 auth-query 端点既不得丢弃
// 它也不得换取会话，轮询客户端保持等待（而非 OauthExpired）。
func TestOauthQueryWaitsForBindPendingState(t *testing.T) {
	setupOauthQueryEnv(t, "file:oauth_query_bind_pending?mode=memory&cache=shared")

	user := model.User{Username: "pending-target", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := service.DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	const key = "bind-pending-query-1"
	service.AllService.OauthService.SetOauthCache(key, &service.OauthCacheItem{
		Action:   service.OauthActionTypeBindPending,
		Op:       "google",
		OpenId:   "openid-1",
		Username: "pending-user",
		UserId:   0, // 登录尚未完成
	}, 5*60)
	t.Cleanup(func() { service.AllService.OauthService.DeleteOauthCache(key) })

	engine := newOauthQueryEngine()
	w := getOauthQuery(t, engine, key)
	if w.Code != http.StatusOK {
		t.Fatalf("bind_pending poll status = %d, want 200", w.Code)
	}
	var tokens int64
	if err := service.DB.Model(&model.UserToken{}).Where("user_id = ?", user.Id).Count(&tokens).Error; err != nil {
		t.Fatal(err)
	}
	if tokens != 0 {
		t.Fatal("bind_pending state produced a session via the public auth-query endpoint")
	}
	if service.AllService.OauthService.GetOauthCache(key) == nil {
		t.Fatal("bind_pending state was discarded while the client is still polling")
	}
}
