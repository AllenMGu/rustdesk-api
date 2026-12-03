package http

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/lib/jwt"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/lejianwen/rustdesk-api/v2/utils"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupLoginRoutes(t *testing.T, policy utils.SecurityPolicy) *gin.Engine {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(".."); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(cwd); err != nil {
			t.Error(err)
		}
	})
	oldConfig, oldLimiter, oldLogger, oldLocalizer, oldValidator := global.Config, global.LoginLimiter, global.Logger, global.Localizer, global.Validator
	t.Cleanup(func() {
		global.LoginLimiter.Stop()
		global.Config, global.LoginLimiter, global.Logger, global.Localizer, global.Validator = oldConfig, oldLimiter, oldLogger, oldLocalizer, oldValidator
	})
	global.Config = config.Config{Gin: config.Gin{Mode: gin.TestMode, ResourcesPath: "resources"}}
	global.LoginLimiter = utils.NewLoginLimiter(policy)
	global.Logger = logrus.New()
	global.Logger.SetOutput(io.Discard)
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	global.ApiInitValidator()
	return newAPIEngine()
}

func requestFromSharedIP(engine *gin.Engine, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "192.0.2.23:8080"
	req.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func postPasswordLogin(engine *gin.Engine, path, username string) *httptest.ResponseRecorder {
	return requestFromSharedIP(engine, http.MethodPost, path, `{"username":"`+username+`","password":"sample-password"}`, nil)
}

func TestBannedIPLoginResponsesThroughFullRouter(t *testing.T) {
	engine := setupLoginRoutes(t, utils.SecurityPolicy{CaptchaThreshold: -1, BanThreshold: 1})
	global.LoginLimiter.RecordFailedAttempt("192.0.2.23")
	desktop := postPasswordLogin(engine, "/api/login", "desktop-user")
	if desktop.Code != http.StatusTooManyRequests || desktop.Header().Get("Retry-After") == "" || desktop.Body.String() != `{"error":"Banned"}` {
		t.Fatalf("desktop ban response: %d %v %q", desktop.Code, desktop.Header(), desktop.Body.String())
	}
	admin := postPasswordLogin(engine, "/api/admin/login", "admin-user")
	if admin.Code != http.StatusOK || !strings.Contains(admin.Body.String(), `"code":423`) {
		t.Fatalf("admin ban response: %d %q", admin.Code, admin.Body.String())
	}
}

func TestPasswordRoutesShareLDAPConcurrencyBudget(t *testing.T) {
	engine := setupLoginRoutes(t, utils.SecurityPolicy{CaptchaThreshold: -1, AuthConcurrency: 1})
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldService, oldLogger := service.DB, service.AllService, service.Logger
	defer func() { service.DB, service.AllService, service.Logger = oldDB, oldService, oldLogger }()
	service.DB, service.Logger = db, global.Logger
	service.AllService = &service.Service{LdapService: service.NewLdapService(config.Ldap{
		Enable: true, Url: "ldap://" + listener.Addr().String(), BaseDn: "dc=example,dc=test",
		ConnectTimeout: time.Second, OperationTimeout: 5 * time.Second,
	}, global.Logger)}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- postPasswordLogin(engine, "/api/admin/login", "first-user") }()
	conn, err := listener.AcceptTCP()
	if err != nil {
		<-first
		t.Fatalf("first login did not reach the LDAP listener: %v", err)
	}
	// Keep the first LDAP operation open while submitting a different username
	// through the desktop route. A second LDAP request must never be admitted.
	second := postPasswordLogin(engine, "/api/login", "other-user")
	conn.Close()
	firstResult := <-first
	if second.Code != http.StatusTooManyRequests || second.Header().Get("Retry-After") == "" {
		t.Fatalf("second password request was not throttled: %d %q", second.Code, second.Body.String())
	}
	if firstResult.Code != http.StatusOK || !strings.Contains(firstResult.Body.String(), "UsernameOrPasswordError") {
		t.Fatalf("unexpected first response after closing test LDAP connection: %d %q", firstResult.Code, firstResult.Body.String())
	}
}

func setupDeviceLoginRoutes(t *testing.T, policy utils.SecurityPolicy) (*gin.Engine, *gorm.DB) {
	t.Helper()
	engine := setupLoginRoutes(t, policy)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Peer{}, &model.User{}, &model.UserToken{}, &model.AuditConn{},
		&model.AuditFile{}, &model.LoginLog{}, &model.PeerOwnershipAudit{}); err != nil {
		t.Fatal(err)
	}

	oldDB, oldService, oldLogger, oldConfig, oldServiceJWT := service.DB, service.AllService, service.Logger, service.Config, service.Jwt
	oldJWT, oldIPLimiter, oldDeviceLimiter := global.Jwt, global.RateLimiter, global.DeviceRateLimiter
	global.Jwt = &jwt.Jwt{}
	global.RateLimiter, global.DeviceRateLimiter = utils.NewRateLimiter(), utils.NewRateLimiter()
	service.DB, service.AllService, service.Logger, service.Config, service.Jwt = db, &service.Service{}, global.Logger, &global.Config, global.Jwt
	t.Cleanup(func() {
		global.RateLimiter.Stop()
		global.DeviceRateLimiter.Stop()
		global.Jwt, global.RateLimiter, global.DeviceRateLimiter = oldJWT, oldIPLimiter, oldDeviceLimiter
		service.DB, service.AllService, service.Logger, service.Config, service.Jwt = oldDB, oldService, oldLogger, oldConfig, oldServiceJWT
	})
	return engine, db
}

func TestLoginIPBanLeavesTelemetryAndAuthenticatedRoutesAvailable(t *testing.T) {
	engine, db := setupDeviceLoginRoutes(t, utils.SecurityPolicy{CaptchaThreshold: -1, BanThreshold: 1})
	admin := true
	user := model.User{Username: "sample-user", IsAdmin: &admin}
	peer := model.Peer{Id: "nat-device", Uuid: "Abc123"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	peer.UserId = user.Id
	if err := db.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.UserToken{UserId: user.Id, Token: "sample-session", ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
		t.Fatal(err)
	}
	global.LoginLimiter.RecordFailedAttempt("192.0.2.23")
	if w := postPasswordLogin(engine, "/api/login", user.Username); w.Code != http.StatusTooManyRequests {
		t.Fatalf("desktop ban not enforced: %d %q", w.Code, w.Body)
	}
	for _, req := range []struct {
		method, path, body, want string
		headers                  map[string]string
	}{
		{http.MethodPost, "/api/heartbeat", `{"id":"nat-device","uuid":"Abc123"}`, "{}", nil},
		{http.MethodPost, "/api/sysinfo", `{"id":"nat-device","uuid":"Abc123","hostname":"new-host"}`, "SYSINFO_UPDATED", nil},
		{http.MethodPost, "/api/audit/conn", `{"action":"new","conn_id":1,"id":"nat-device","uuid":"Abc123"}`, `"code":0`, nil},
		{http.MethodPost, "/api/audit/file", `{"id":"nat-device","uuid":"Abc123","peer_id":"sample","info":"{}"}`, `"code":0`, nil},
		{http.MethodGet, "/api/user/info", "", `sample-user`, map[string]string{"Authorization": "Bearer sample-session"}},
		{http.MethodGet, "/api/admin/peer/ownership-audit", "", `"code":0`, map[string]string{"api-token": "sample-session"}},
		{http.MethodPost, "/api/admin/logout", "", `"code":0`, map[string]string{"api-token": "sample-session"}},
	} {
		w := requestFromSharedIP(engine, req.method, req.path, req.body, req.headers)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), req.want) {
			t.Errorf("%s: %d %q", req.path, w.Code, w.Body)
		}
	}
	if err := db.First(&peer).Error; err != nil || peer.UserId != user.Id || peer.LastOnlineTime == 0 || peer.Hostname != "new-host" {
		t.Fatalf("telemetry did not update peer, or logout changed owner: %+v, err=%v", peer, err)
	}
	for _, table := range []any{&model.AuditConn{}, &model.AuditFile{}} {
		var written int64
		if err := db.Model(table).Count(&written).Error; err != nil || written != 1 {
			t.Fatalf("%T was not written: %d, err=%v", table, written, err)
		}
	}
	var sessions int64
	if err := db.Model(&model.UserToken{}).Count(&sessions).Error; err != nil || sessions != 0 {
		t.Fatalf("admin logout did not revoke the session: %d, err=%v", sessions, err)
	}
}

func TestDeviceOwnershipThroughDesktopRoutesInBothOrders(t *testing.T) {
	engine, db := setupDeviceLoginRoutes(t, utils.SecurityPolicy{CaptchaThreshold: -1})
	password, err := utils.EncryptPassword("sample-password")
	if err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "sample-user", Password: password}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	for _, first := range []string{"login", "sysinfo"} {
		t.Run(first, func(t *testing.T) {
			id := "device-" + first
			var session string
			register := func() {
				t.Helper()
				w := requestFromSharedIP(engine, http.MethodPost, "/api/sysinfo", `{"id":"`+id+`","uuid":"uuid"}`, nil)
				if w.Code != http.StatusOK || w.Body.String() != "SYSINFO_UPDATED" {
					t.Fatalf("registration: %d %q", w.Code, w.Body)
				}
			}
			login := func() {
				t.Helper()
				w := requestFromSharedIP(engine, http.MethodPost, "/api/login", `{"username":"sample-user","password":"sample-password","id":"`+id+`","uuid":"uuid"}`, nil)
				var response struct {
					AccessToken string `json:"access_token"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK || response.AccessToken == "" {
					t.Fatalf("login: %d %q", w.Code, w.Body)
				}
				session = response.AccessToken
			}
			if first == "login" {
				login()
				register()
			} else {
				register()
				login()
			}
			w := requestFromSharedIP(engine, http.MethodPost, "/api/logout", "", map[string]string{"Authorization": "Bearer " + session})
			if w.Code != http.StatusOK {
				t.Fatalf("logout: %d %q", w.Code, w.Body)
			}
			var peer model.Peer
			if err := db.Where("id = ?", id).First(&peer).Error; err != nil || peer.UserId != user.Id || !peer.InitialClaimClosed {
				t.Fatalf("unexpected owner after registration and logout: %+v, err=%v", peer, err)
			}
		})
	}
}
