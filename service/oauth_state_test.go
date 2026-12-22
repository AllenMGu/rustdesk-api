package service

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

// TestConsumeOauthCacheIsAtomic 回归 Issue #30 10：一次性授权状态必须原子
// 消费——并发持有同一 state 的调用者中恰好一个获得条目。
func TestConsumeOauthCacheIsAtomic(t *testing.T) {
	key := "atomic-consume-key"
	(&OauthService{}).SetOauthCache(key, &OauthCacheItem{Action: OauthActionTypeLogin, Op: "google"}, 5*60)
	t.Cleanup(func() { (&OauthService{}).DeleteOauthCache(key) })

	const racers = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	winners := 0
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := (&OauthService{}).ConsumeOauthCache(key); ok {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if winners != 1 {
		t.Fatalf("one-time state was consumed %d times, want exactly 1", winners)
	}
	if got := (&OauthService{}).GetOauthCache(key); got != nil {
		t.Fatal("state survived consumption")
	}
}

// TestOauthCachePublicViewExcludesSecrets 回归 Issue #30 10：缓存状态的
// 对外投影不得包含 PKCE verifier、nonce、openid、设备标识或绑定用户 id。
func TestOauthCachePublicViewExcludesSecrets(t *testing.T) {
	item := &OauthCacheItem{
		UserId: 7, Id: "device-1", Op: "google", Action: OauthActionTypeLogin,
		Uuid: "uuid-1", DeviceName: "dev-name", DeviceOs: "linux", DeviceType: "web",
		OpenId: "openid-secret", Username: "alice", Name: "Alice", Email: "a@b.c",
		Verifier: "verifier-secret", Nonce: "nonce-secret",
	}
	view := item.PublicView()
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	serialized := string(data)
	for _, leak := range []string{
		"verifier-secret", "nonce-secret", "openid-secret",
		"device-1", "uuid-1", "dev-name", `"user_id"`, `"action"`,
	} {
		if strings.Contains(serialized, leak) {
			t.Fatalf("public view leaks %q: %s", leak, serialized)
		}
	}
	if view.Op != "google" || view.Username != "alice" || view.Name != "Alice" || view.Email != "a@b.c" {
		t.Fatalf("public view missing display fields: %+v", view)
	}
}
