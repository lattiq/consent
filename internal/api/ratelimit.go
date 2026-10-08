package api

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// ProblemRateLimited is the slug of a 429 response.
const ProblemRateLimited = "rate_limited"

// Limit is a token bucket: Rate requests per second with bursts up to Burst. A zero Rate is off.
type Limit struct {
	Rate  float64
	Burst int
}

// RateLimits configure the optional in-process limiter. The zero value is off. Each instance
// counts for itself, so the effective limit across N instances is N times the setting; use a
// gateway for a global limit.
type RateLimits struct {
	// IP limits each client address before the credential is checked, which bounds key guessing.
	IP Limit
	// Caller limits each system or staff subject after authentication.
	Caller Limit
	// IPHeader names a header set by a trusted proxy, such as X-Real-IP or X-Forwarded-For.
	// The last address in it is the client. Empty uses the connection's remote address.
	IPHeader string
}

func (l RateLimits) enabled() bool { return l.IP.Rate > 0 || l.Caller.Rate > 0 }

// limiter holds one token bucket per key and forgets keys idle for idleAfter.
type limiter struct {
	limit Limit
	now   func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	lim  *rate.Limiter
	seen time.Time
}

const (
	idleAfter  = 10 * time.Minute
	maxBuckets = 100_000
)

func newLimiter(l Limit) *limiter {
	if l.Rate <= 0 {
		return nil
	}
	l.Burst = max(l.Burst, 1)
	return &limiter{limit: l, now: time.Now, buckets: map[string]*bucket{}}
}

// allow takes a token for key. It reports false with the time until one is free when the key is
// over its limit. A nil limiter and an empty key allow everything: the limiter fails open.
func (l *limiter) allow(key string) (ok bool, wait time.Duration) {
	if l == nil || key == "" {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	// A full table is swept at most once a second, so a flood of new keys cannot make every
	// request scan it under the lock.
	if now.Sub(l.swept) > time.Minute || (len(l.buckets) >= maxBuckets && now.Sub(l.swept) > time.Second) {
		for k, b := range l.buckets {
			if now.Sub(b.seen) > idleAfter {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= maxBuckets {
			return true, 0 // table full of active keys: fail open rather than grow without bound
		}
		b = &bucket{lim: rate.NewLimiter(rate.Limit(l.limit.Rate), l.limit.Burst)}
		l.buckets[key] = b
	}
	b.seen = now
	r := b.lim.ReserveN(now, 1)
	if d := r.DelayFrom(now); d > 0 {
		r.CancelAt(now)
		return false, d
	}
	return true, 0
}

// limits is the pair of limiters a Server builds from RateLimits.
type limits struct {
	ip, caller *limiter
	header     string
}

func newLimits(c RateLimits) *limits {
	if !c.enabled() {
		return nil
	}
	return &limits{ip: newLimiter(c.IP), caller: newLimiter(c.Caller), header: c.IPHeader}
}

// clientIP is the address to limit by, or "" when it cannot be determined.
func (l *limits) clientIP(r *http.Request) string {
	if l.header != "" {
		if v := r.Header.Get(l.header); v != "" {
			v = strings.TrimSpace(v[strings.LastIndex(v, ",")+1:])
			if ip := net.ParseIP(v); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	return host
}

// retryAfter renders wait as whole seconds, at least 1, for the Retry-After header.
func retryAfter(wait time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(wait.Seconds()))))
}

// limited is the error that renders as 429 with Retry-After.
type limited struct{ wait time.Duration }

func (e *limited) Error() string { return "rate limit exceeded" }
