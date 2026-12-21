package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/config"
	log "github.com/sirupsen/logrus"
)

// TestOAuthHTTPClientAlwaysBounded 回归 Issue #30 23：无论代理是否启用、
// 代理配置是否合法，getHTTPClientWithProxy 都不得返回无超时的
// http.DefaultClient——挂起的 IdP 端点不能再无限占用服务器资源。
func TestOAuthHTTPClientAlwaysBounded(t *testing.T) {
	oldConfig := Config
	oldLogger := Logger
	Config = &config.Config{}
	Logger = log.New() // 代理告警路径需要非 nil Logger
	t.Cleanup(func() { Config, Logger = oldConfig, oldLogger })

	cases := []struct {
		name  string
		proxy config.Proxy
	}{
		{"non-proxy", config.Proxy{}},
		{"proxy-empty-host", config.Proxy{Enable: true, Host: ""}},
		{"proxy-invalid-host", config.Proxy{Enable: true, Host: "://invalid"}},
		{"proxy-valid", config.Proxy{Enable: true, Host: "http://127.0.0.1:10808"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			Config.Proxy = tc.proxy
			client := getHTTPClientWithProxy()
			if client == nil {
				t.Fatal("nil client returned")
			}
			if client == http.DefaultClient {
				t.Fatal("http.DefaultClient (no timeout) was returned")
			}
			if client.Timeout != oauthHTTPTimeout {
				t.Fatalf("client timeout = %v, want %v", client.Timeout, oauthHTTPTimeout)
			}
		})
	}
}

// TestOAuthContextHasDeadline 回归 Issue #30 23：OAuth HTTP 往返使用的上下文
// 带有显式截止时间，而非无限期的 background。
func TestOAuthContextHasDeadline(t *testing.T) {
	ctx, cancel := oauthContext()
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("oauth context has no deadline")
	}
	if remaining := time.Until(deadline); remaining <= 0 || remaining > oauthHTTPTimeout {
		t.Fatalf("deadline remaining = %v, want in (0, %v]", remaining, oauthHTTPTimeout)
	}
}
