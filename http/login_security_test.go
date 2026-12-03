package http

import (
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

func postPasswordLogin(engine *gin.Engine, path, username string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"username":"`+username+`","password":"sample-password"}`))
	req.RemoteAddr = "192.0.2.23:8080"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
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
