// Package ratelimit keeps a token bucket per caller.
package ratelimit

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// A Limit is a token bucket per caller: a burst of requests goes straight through, after
// which they are let through at the steady rate.
type Limit struct {
	PerSecond rate.Limit
	Burst     int
}

// maxTracked caps how many callers a guard remembers at once.
const maxTracked = 10000

// Guard holds the buckets. serve turns it on; off, the tests can make as many requests
// as they need.
type Guard struct {
	On      bool
	Now     func() time.Time
	mu      sync.Mutex
	buckets map[string]*rate.Limiter
}

func (g *Guard) clock() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// Take spends a token from who's bucket, or says how long until there is one. A refused
// request spends nothing, so a caller that waits as told gets through.
func (g *Guard) Take(who string, limit Limit) time.Duration {
	if !g.On {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock()
	b := g.buckets[who]
	if b == nil {
		if len(g.buckets) >= maxTracked {
			g.dropFull(now)
		}
		if g.buckets == nil {
			g.buckets = map[string]*rate.Limiter{}
		}
		b = rate.NewLimiter(limit.PerSecond, limit.Burst)
		// Past the cap a caller still gets a bucket, just one that isn't kept.
		if len(g.buckets) < maxTracked {
			g.buckets[who] = b
		}
	}
	res := b.ReserveN(now, 1)
	wait := res.DelayFrom(now)
	if wait > 0 {
		res.CancelAt(now)
	}
	return wait
}

// dropFull forgets buckets that have filled up again: a new one starts just as full.
func (g *Guard) dropFull(now time.Time) {
	for who, b := range g.buckets {
		if b.TokensAt(now) >= float64(b.Burst()) {
			delete(g.buckets, who)
		}
	}
}
