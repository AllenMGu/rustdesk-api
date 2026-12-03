package global

import (
	"sync"
	"sync/atomic"

	"github.com/sirupsen/logrus"
)

var telemetryDrops sync.Map

// RecordTelemetryDrop uses fixed endpoint and reason labels supplied by the callers.
func RecordTelemetryDrop(endpoint, reason string) {
	key := endpoint + "." + reason
	counter, ok := telemetryDrops.Load(key)
	if !ok {
		counter, _ = telemetryDrops.LoadOrStore(key, new(atomic.Uint64))
	}
	count := counter.(*atomic.Uint64).Add(1)
	if count == 1 || count%100 == 0 {
		Logger.WithFields(logrus.Fields{"endpoint": endpoint, "reason": reason, "total": count}).Warn("telemetry record dropped")
	}
}

// TelemetryDropCounts returns the process-local ingestion drop counters.
func TelemetryDropCounts() map[string]uint64 {
	counts := make(map[string]uint64)
	telemetryDrops.Range(func(key, counter any) bool {
		counts[key.(string)] = counter.(*atomic.Uint64).Load()
		return true
	})
	counts["limiter.telemetry_ip.capacity"] = RateLimiter.CapacityRejected()
	counts["limiter.telemetry_device.capacity"] = DeviceRateLimiter.CapacityRejected()
	counts["limiter.login_ip.capacity"] = LoginLimiter.RequestCapacityRejected()
	counts["limiter.login_state.capacity"] = LoginLimiter.StateCapacityRejected()
	return counts
}
