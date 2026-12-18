package remote

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/time/rate"
)

// Limiter is a per-key token bucket.
type Limiter interface {
	// Allow takes one token for key. When none is left it returns false and
	// how long to wait for the next one.
	Allow(ctx context.Context, key string) (bool, time.Duration)
}

// NewLimiter returns a Redis limiter when rdb is not nil (shared by all
// replicas), otherwise an in-memory one.
func NewLimiter(rdb redis.UniversalClient, name string, perSecond float64, burst int, logger *slog.Logger) Limiter {
	if rdb != nil {
		return &redisLimiter{rdb: rdb, prefix: "mcp:rl:" + name + ":", rate: perSecond, burst: burst, logger: logger}
	}
	return newMemoryLimiter(perSecond, burst)
}

type memoryLimiter struct {
	mu      sync.Mutex
	rate    rate.Limit
	burst   int
	buckets map[string]*memBucket
	lastGC  time.Time
}

type memBucket struct {
	limiter *rate.Limiter
	seen    time.Time
}

func newMemoryLimiter(perSecond float64, burst int) *memoryLimiter {
	return &memoryLimiter{rate: rate.Limit(perSecond), burst: burst, buckets: map[string]*memBucket{}, lastGC: time.Now()}
}

func (l *memoryLimiter) Allow(_ context.Context, key string) (bool, time.Duration) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastGC) > time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.seen) > time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastGC = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &memBucket{limiter: rate.NewLimiter(l.rate, l.burst)}
		l.buckets[key] = b
	}
	b.seen = now
	r := b.limiter.ReserveN(now, 1)
	if delay := r.DelayFrom(now); delay > 0 {
		r.CancelAt(now)
		return false, delay
	}
	return true, 0
}

// tokenBucketScript keeps {tokens, timestamp} in a hash. It reads the clock
// with TIME so replicas with skewed clocks share one bucket correctly.
var tokenBucketScript = redis.NewScript(`
local rate = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local data = redis.call('HMGET', KEYS[1], 'tokens', 'ts')
local tokens = tonumber(data[1])
local ts = tonumber(data[2])
if tokens == nil or ts == nil then
  tokens = burst
  ts = now
end
local elapsed = math.max(0, now - ts)
tokens = math.min(burst, tokens + elapsed * rate / 1000)
local allowed = 0
local wait = 0
if tokens >= 1 then
  tokens = tokens - 1
  allowed = 1
else
  wait = math.ceil((1 - tokens) * 1000 / rate)
end
redis.call('HSET', KEYS[1], 'tokens', tostring(tokens), 'ts', tostring(now))
redis.call('PEXPIRE', KEYS[1], math.ceil(burst * 1000 / rate) + 1000)
return {allowed, wait}
`)

type redisLimiter struct {
	rdb    redis.UniversalClient
	prefix string
	rate   float64
	burst  int
	logger *slog.Logger
}

func (l *redisLimiter) Allow(ctx context.Context, key string) (bool, time.Duration) {
	res, err := tokenBucketScript.Run(ctx, l.rdb, []string{l.prefix + key}, l.rate, l.burst).Int64Slice()
	if err != nil || len(res) != 2 {
		// Fail open: a Redis outage must not take the MCP server down.
		l.logger.Warn("rate limiter unavailable, allowing request", "error", err)
		return true, 0
	}
	if res[0] == 1 {
		return true, 0
	}
	return false, time.Duration(res[1]) * time.Millisecond
}

// retryAfterSeconds rounds a wait up to whole seconds for Retry-After.
func retryAfterSeconds(d time.Duration) int {
	return int(math.Max(1, math.Ceil(d.Seconds())))
}
