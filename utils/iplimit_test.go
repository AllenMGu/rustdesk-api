package utils

import (
	"hash/maphash"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestRateLimiterEnforcesLimit(t *testing.T) {
	rl := NewRateLimiter()
	defer rl.Stop()

	key := "192.168.1.1"
	// 限额 3 次/分钟
	for i := 0; i < 3; i++ {
		if !rl.Allow(key, 3, time.Minute) {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}
	if rl.Allow(key, 3, time.Minute) {
		t.Error("4th request within window should be rejected")
	}
	// 其它 key 不受影响
	if !rl.Allow("10.0.0.1", 3, time.Minute) {
		t.Error("other key should be allowed")
	}
}

func TestRateLimiterWindowExpiry(t *testing.T) {
	rl := NewRateLimiter()
	defer rl.Stop()

	key := "192.168.1.1"
	if !rl.Allow(key, 1, 100*time.Millisecond) {
		t.Fatal("first request should be allowed")
	}
	if rl.Allow(key, 1, 100*time.Millisecond) {
		t.Fatal("second request within window should be rejected")
	}
	time.Sleep(150 * time.Millisecond)
	if !rl.Allow(key, 1, 100*time.Millisecond) {
		t.Error("request after window expiry should be allowed")
	}
}

func TestRateLimiterUnlimited(t *testing.T) {
	rl := NewRateLimiter()
	defer rl.Stop()

	key := "192.168.1.1"
	for i := 0; i < 10; i++ {
		if !rl.Allow(key, 0, time.Minute) {
			t.Fatal("limit 0 means unlimited")
		}
	}
}

func TestRateLimiterCapacityUnderKeyChurn(t *testing.T) {
	rl := NewRateLimiter()
	t.Cleanup(rl.Stop)
	if !rl.Allow("established", 2, time.Minute) {
		t.Fatal("established key denied")
	}
	var accepted int
	for i := 0; i < rateShardCount*rateKeysPerShard*2; i++ {
		if rl.Allow(strconv.Itoa(i), 50000, time.Minute) {
			accepted++
		}
	}
	if accepted == 0 || accepted >= rateShardCount*rateKeysPerShard {
		t.Fatalf("invalid number of retained keys: %d", accepted)
	}
	if !rl.Allow("established", 2, time.Minute) || rl.Allow("established", 2, time.Minute) {
		t.Fatal("key churn interfered with the established budget")
	}
	rl.cleanup(time.Now().Add(time.Minute))
	for i := range rl.shards {
		if len(rl.shards[i].windows) != 0 {
			t.Fatal("expired windows were retained")
		}
	}
}

func BenchmarkRateLimiterParallel(b *testing.B) {
	rl := NewRateLimiter()
	defer rl.Stop()
	var next atomic.Uint64
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		key := "device-" + strconv.FormatUint(next.Add(1), 10)
		for pb.Next() {
			rl.Allow(key, 1_000_000_000, time.Minute)
		}
	})
}

func TestRateLimiterReclaimsCapacityDuringAdmission(t *testing.T) {
	rl := NewRateLimiter()
	t.Cleanup(rl.Stop)
	key := "legitimate-new-source"
	shard := &rl.shards[maphash.String(rl.seed, key)%rateShardCount]
	shard.mu.Lock()
	until := time.Now().Add(time.Minute)
	for i := 0; i < rateKeysPerShard; i++ {
		shard.windows[strconv.Itoa(i)] = rateWindow{hits: 1, until: until}
	}
	shard.nextExpiry = until
	shard.mu.Unlock()
	if rl.Allow(key, 1, time.Minute) || rl.CapacityRejected() != 1 {
		t.Fatal("full shard should record a capacity denial")
	}
	shard.mu.Lock()
	shard.nextExpiry = time.Now().Add(-time.Second)
	shard.windows["0"] = rateWindow{hits: 1, until: shard.nextExpiry}
	shard.mu.Unlock()
	if !rl.Allow(key, 1, time.Minute) {
		t.Fatal("new source should use a slot as soon as it expires")
	}
	if rl.Allow(key, 1, time.Minute) || rl.CapacityRejected() != 1 {
		t.Fatal("per-key throttling must not increment the capacity counter")
	}
}
