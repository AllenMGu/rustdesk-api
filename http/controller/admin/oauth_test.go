package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// setupOauthBindTestEnv 为 BindConfirm 状态机测试准备最小运行环境：
// in-memory sqlite（User/UserThird/Oauth）、OauthService、UserService 与
// i18n/日志桩，测试结束恢复原值。
func setupOauthBindTestEnv(t *testing.T, dsn string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.User{}, &model.UserThird{}, &model.Oauth{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	previousDB, previousAllService := service.DB, service.AllService
	previousLogger, previousLocalizer := global.Logger, global.Localizer
	service.DB = db
	service.AllService = &service.Service{
		UserService:  &service.UserService{},
		OauthService: &service.OauthService{},
	}
	global.Logger = logrus.New()
	global.Localizer = func(lang string) *i18n.Localizer {
		return i18n.NewLocalizer(i18n.NewBundle(language.English), "en")
	}
	t.Cleanup(func() {
		service.DB = previousDB
		service.AllService = previousAllService
		global.Logger = previousLogger
		global.Localizer = previousLocalizer
		_ = sqlDB.Close()
	})
}

// newOauthBindEngine 挂载 BindConfirm 并向上下文注入执行确认的管理员（curUser）。
func newOauthBindEngine(adminUser *model.User) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/api/admin/oauth/bind-confirm", func(c *gin.Context) {
		c.Set("curUser", adminUser)
		(&Oauth{}).BindConfirm(c)
	})
	return engine
}

func postBindConfirm(t *testing.T, engine *gin.Engine, code string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/admin/oauth/bind-confirm", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

// TestBindConfirmAcceptsBindPendingAndHandsBackToLogin 回归 Issue #30 复审 P1-3：
// 未绑定用户首次登录（关闭自动注册）后状态为 bind_pending；管理员确认绑定后，
// 状态交还登录流（Action=login + UserId，不丢弃），原客户端轮询得以完成；
// 重复确认被拒绝（状态已是 login，不可再作为绑定消费）。
func TestBindConfirmAcceptsBindPendingAndHandsBackToLogin(t *testing.T) {
	setupOauthBindTestEnv(t, "file:oauth_bind_confirm?mode=memory&cache=shared")

	// GetTypeByOp 需要 provider 配置存在。
	if err := service.DB.Create(&model.Oauth{Op: "google", OauthType: "google"}).Error; err != nil {
		t.Fatal(err)
	}
	admin := model.User{Username: "confirm-admin", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := service.DB.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	const key = "bind-pending-confirm-1"
	service.AllService.OauthService.SetOauthCache(key, &service.OauthCacheItem{
		Action:   service.OauthActionTypeBindPending,
		Op:       "google",
		OpenId:   "openid-1",
		Username: "pending-user",
		Name:     "Pending User",
		Email:    "Pending@Example.com",
	}, 5*60)
	t.Cleanup(func() { service.AllService.OauthService.DeleteOauthCache(key) })

	engine := newOauthBindEngine(&admin)
	postBindConfirm(t, engine, key)

	// 绑定行已创建（open_id 完整、email 小写化）。
	var bindings []model.UserThird
	if err := service.DB.Where("user_id = ? AND op = ?", admin.Id, "google").Find(&bindings).Error; err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 {
		t.Fatalf("binding rows = %d, want 1", len(bindings))
	}
	if bindings[0].OpenId != "openid-1" || bindings[0].Email != "pending@example.com" {
		t.Fatalf("unexpected binding row: %+v", bindings[0])
	}

	// 状态交还登录流：Action=login + UserId，且未被丢弃（原客户端轮询可完成）。
	cached := service.AllService.OauthService.GetOauthCache(key)
	if cached == nil {
		t.Fatal("bind_pending state was discarded instead of handed back to the login flow")
	}
	if cached.Action != service.OauthActionTypeLogin || cached.UserId != admin.Id {
		t.Fatalf("cache after confirm = action=%q userId=%d, want action=login userId=%d", cached.Action, cached.UserId, admin.Id)
	}

	// 重复确认被拒绝：状态已是 login，不再作为绑定消费，绑定行不增加。
	postBindConfirm(t, engine, key)
	var count int64
	if err := service.DB.Model(&model.UserThird{}).Where("user_id = ? AND op = ?", admin.Id, "google").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("duplicate confirm created extra bindings: count = %d, want 1", count)
	}
}

// TestBindConfirmRejectsLoginState 回归 Issue #30 10 / 复审 P1-3：纯 LOGIN
// 状态不得被 BindConfirm 交叉消费（只有 bind / bind_pending 可确认）。
func TestBindConfirmRejectsLoginState(t *testing.T) {
	setupOauthBindTestEnv(t, "file:oauth_bind_confirm_login?mode=memory&cache=shared")
	if err := service.DB.Create(&model.Oauth{Op: "google", OauthType: "google"}).Error; err != nil {
		t.Fatal(err)
	}
	admin := model.User{Username: "confirm-admin2", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := service.DB.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	const key = "login-state-confirm-1"
	service.AllService.OauthService.SetOauthCache(key, &service.OauthCacheItem{
		Action: service.OauthActionTypeLogin,
		Op:     "google",
		OpenId: "openid-2",
	}, 5*60)
	t.Cleanup(func() { service.AllService.OauthService.DeleteOauthCache(key) })

	engine := newOauthBindEngine(&admin)
	postBindConfirm(t, engine, key)

	var count int64
	if err := service.DB.Model(&model.UserThird{}).Where("user_id = ?", admin.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("login state was cross-consumed by BindConfirm: %d bindings", count)
	}
}
