package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// setupHealthTestEnv 准备健康检查端点测试环境（补齐 versions 表）。
func setupHealthTestEnv(t *testing.T, dsn string) {
	t.Helper()
	setupSecurityTestEnv(t, dsn)
	if err := service.DB.AutoMigrate(&model.Version{}); err != nil {
		t.Fatal(err)
	}
}

func newHealthEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/api/health", (&Index{}).Health)
	return engine
}

func getHealth(t *testing.T, engine *gin.Engine) (int, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	var payload map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid health payload: %v (%s)", err, w.Body.String())
	}
	return w.Code, payload
}

// TestHealthEndpointReportsBusinessState 回归 Issue #30 32：健康端点报告
// 真实业务状态——数据库迁移版本与 LDAP 配置状态，而不仅是进程存在。
func TestHealthEndpointReportsBusinessState(t *testing.T) {
	setupHealthTestEnv(t, "file:health_ok?mode=memory&cache=shared")
	// Issue #30 re-review 1e6504d0 P1-1: track the migration target instead of
	// a hard-coded version — the "up to date" fixture must equal DatabaseVersion.
	if err := service.DB.Create(&model.Version{Version: model.DatabaseVersion}).Error; err != nil {
		t.Fatal(err)
	}
	code, payload := getHealth(t, newHealthEngine())
	if code != http.StatusOK {
		t.Fatalf("health status = %d, want 200: %+v", code, payload)
	}
	if payload["status"] != "ok" {
		t.Fatalf("status = %v, want ok", payload["status"])
	}
	if version, ok := payload["db_migration_version"].(float64); !ok || version != float64(model.DatabaseVersion) {
		t.Fatalf("db_migration_version = %v, want %d", payload["db_migration_version"], model.DatabaseVersion)
	}
	if enabled, ok := payload["ldap_enabled"].(bool); !ok || enabled {
		t.Fatalf("ldap_enabled = %v, want false (LDAP not configured)", payload["ldap_enabled"])
	}
	if recovery, ok := payload["ldap_recovery"].(bool); !ok || recovery {
		t.Fatalf("ldap_recovery = %v, want false", payload["ldap_recovery"])
	}
}

// TestHealthEndpointFailsWhenMigrationsIncomplete 回归 Issue #30 32：
// 迁移历史为空（versions 表不存在或无记录）时返回 503——容器不得被判定
// 为健康。
func TestHealthEndpointFailsWhenMigrationsIncomplete(t *testing.T) {
	t.Run("empty versions table", func(t *testing.T) {
		setupHealthTestEnv(t, "file:health_empty?mode=memory&cache=shared")
		code, payload := getHealth(t, newHealthEngine())
		if code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503: %+v", code, payload)
		}
		if payload["status"] != "error" {
			t.Fatalf("status = %v, want error", payload["status"])
		}
	})
	t.Run("missing versions table", func(t *testing.T) {
		setupSecurityTestEnv(t, "file:health_missing?mode=memory&cache=shared")
		code, _ := getHealth(t, newHealthEngine())
		if code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", code)
		}
	})
	t.Run("database unreachable", func(t *testing.T) {
		setupHealthTestEnv(t, "file:health_unreachable?mode=memory&cache=shared")
		if err := service.DB.Exec("DROP TABLE versions").Error; err != nil {
			t.Fatal(err)
		}
		code, _ := getHealth(t, newHealthEngine())
		if code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", code)
		}
	})
	// Issue #30 复审 P2-5：迁移历史落后于本二进制要求版本的旧数据库不得
	// 被判定为健康（仅有版本记录存在不够）。
	t.Run("database behind the required version", func(t *testing.T) {
		setupHealthTestEnv(t, "file:health_behind?mode=memory&cache=shared")
		if err := service.DB.Create(&model.Version{Version: model.DatabaseVersion - 1}).Error; err != nil {
			t.Fatal(err)
		}
		code, payload := getHealth(t, newHealthEngine())
		if code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503: %+v", code, payload)
		}
		if payload["status"] != "error" {
			t.Fatalf("status = %v, want error", payload["status"])
		}
		if req, ok := payload["required_migration_version"].(float64); !ok || req != float64(model.DatabaseVersion) {
			t.Fatalf("required_migration_version = %v, want %d", payload["required_migration_version"], model.DatabaseVersion)
		}
	})
}
