package channels

import (
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

const (
	// inboundRateLimitIdleTTL is how long an idle sender bucket is kept before
	// it becomes eligible for eviction.
	inboundRateLimitIdleTTL = 10 * time.Minute
	// inboundRateLimitMaxSenders bounds the per-channel bucket map. When the
	// map is full, idle buckets are evicted first and then the least recently
	// seen sender.
	inboundRateLimitMaxSenders = 4096
)

// InboundRateLimitObserver is notified when a sender is dropped by the
// per-sender inbound rate limiter.
type InboundRateLimitObserver func(senderID string)

type inboundRateBucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// inboundRateLimiter rate-limits inbound messages per sender for one channel
// instance. The zero value is not usable; construct it with
// newInboundRateLimiter.
type inboundRateLimiter struct {
	mu sync.Mutex

	perMinute int
	burst     int
	buckets   map[string]*inboundRateBucket
	now       func() time.Time
}

func newInboundRateLimiter(perMinute, burst int) *inboundRateLimiter {
	if perMinute <= 0 {
		perMinute = config.DefaultInboundRateLimitPerMinute
	}
	if burst <= 0 {
		burst = config.DefaultInboundRateLimitBurst
	}
	return &inboundRateLimiter{
		perMinute: perMinute,
		burst:     burst,
		buckets:   make(map[string]*inboundRateBucket),
		now:       time.Now,
	}
}

// allow reports whether senderID may send one message now. An empty sender is
// never limited because there is no stable identity to key the bucket on.
func (l *inboundRateLimiter) allow(senderID string) bool {
	if l == nil || senderID == "" {
		return true
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.pruneLocked(now)

	bucket := l.buckets[senderID]
	if bucket == nil {
		bucket = &inboundRateBucket{
			limiter: rate.NewLimiter(rate.Limit(float64(l.perMinute)/60.0), l.burst),
		}
		l.buckets[senderID] = bucket
	}
	bucket.lastSeen = now
	return bucket.limiter.AllowN(now, 1)
}

// pruneLocked evicts idle buckets when the map reaches its cap. Callers hold
// l.mu.
func (l *inboundRateLimiter) pruneLocked(now time.Time) {
	if len(l.buckets) < inboundRateLimitMaxSenders {
		return
	}

	for key, bucket := range l.buckets {
		if now.Sub(bucket.lastSeen) > inboundRateLimitIdleTTL {
			delete(l.buckets, key)
		}
	}
	if len(l.buckets) < inboundRateLimitMaxSenders {
		return
	}

	oldestKey := ""
	var oldest time.Time
	for key, bucket := range l.buckets {
		if oldestKey == "" || bucket.lastSeen.Before(oldest) {
			oldestKey = key
			oldest = bucket.lastSeen
		}
	}
	if oldestKey != "" {
		delete(l.buckets, oldestKey)
	}
}
