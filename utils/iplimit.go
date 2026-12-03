package utils

import (
	"hash/maphash"
	"sync"
	"time"
)

const rateShardCount = 64
const rateKeysPerShard = 512

type rateWindow struct {
	until time.Time
	hits  int
}

type rateShard struct {
	mu      sync.Mutex
	windows map[string]rateWindow
}

// RateLimiter keeps one counter per active key. New keys are refused when a
// shard is full so existing keys keep their budgets during high-cardinality traffic.
type RateLimiter struct {
	seed     maphash.Seed
	shards   [rateShardCount]rateShard
	stop     chan struct{}
	stopOnce sync.Once
}

func NewRateLimiter() *RateLimiter {
	rl := &RateLimiter{seed: maphash.MakeSeed(), stop: make(chan struct{})}
	for i := range rl.shards {
		rl.shards[i].windows = make(map[string]rateWindow)
	}
	go rl.cleanupRoutine()
	return rl
}

// Allow records a request in a fixed window beginning with the first request.
// A nonpositive limit or window disables this particular budget.
func (rl *RateLimiter) Allow(key string, limit int, window time.Duration) bool {
	if rl == nil || limit <= 0 || window <= 0 {
		return true
	}
	if len(key) > 1024 {
		return false
	}
	shard := &rl.shards[maphash.String(rl.seed, key)%rateShardCount]
	shard.mu.Lock()
	defer shard.mu.Unlock()

	now := time.Now()
	entry, exists := shard.windows[key]
	if !exists && len(shard.windows) >= rateKeysPerShard {
		return false
	}
	if !now.Before(entry.until) {
		entry = rateWindow{until: now.Add(window)}
	}
	if entry.hits >= limit {
		return false
	}
	entry.hits++
	shard.windows[key] = entry
	return true
}

func (rl *RateLimiter) Stop() {
	if rl != nil {
		rl.stopOnce.Do(func() { close(rl.stop) })
	}
}

func (rl *RateLimiter) cleanupRoutine() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			rl.cleanup(now)
		case <-rl.stop:
			return
		}
	}
}

func (rl *RateLimiter) cleanup(now time.Time) {
	for i := range rl.shards {
		shard := &rl.shards[i]
		shard.mu.Lock()
		for key, entry := range shard.windows {
			if !now.Before(entry.until) {
				delete(shard.windows, key)
			}
		}
		shard.mu.Unlock()
	}
}
