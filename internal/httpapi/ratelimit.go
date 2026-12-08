package httpapi

import (
	"sync"
	"time"
)

const defaultMaxRateBuckets = 65536

type rateBucket struct {
	count   int
	resetAt time.Time
}

// rateLimiter implements a bounded-memory fixed-window per-key limiter.
// When maxBuckets is reached, expired buckets are swept first and then the
// earliest-expiring buckets are evicted so memory stays O(maxBuckets) under
// distributed IP floods.
type rateLimiter struct {
	limit      int
	window     time.Duration
	maxBuckets int

	mu      sync.Mutex
	buckets map[string]*rateBucket
	stopCh  chan struct{}
	once    sync.Once
}

func newRateLimiter(limit int, window time.Duration, maxBuckets int) *rateLimiter {
	if window <= 0 {
		window = time.Minute
	}
	if maxBuckets <= 0 {
		maxBuckets = defaultMaxRateBuckets
	}
	rl := &rateLimiter{
		limit:      limit,
		window:     window,
		maxBuckets: maxBuckets,
		buckets:    make(map[string]*rateBucket),
		stopCh:     make(chan struct{}),
	}
	if limit > 0 {
		go rl.gcLoop()
	}
	return rl
}

// Allow returns whether key may proceed and the retry delay if denied.
func (rl *rateLimiter) Allow(key string) (bool, time.Duration) {
	if rl == nil || rl.limit <= 0 {
		return true, 0
	}
	now := time.Now()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	b, ok := rl.buckets[key]
	if ok && !now.After(b.resetAt) {
		b.count++
		if b.count <= rl.limit {
			return true, 0
		}
		retryAfter := time.Until(b.resetAt)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return false, retryAfter
	}

	if !ok && len(rl.buckets) >= rl.maxBuckets {
		rl.evictLocked(now)
	}

	rl.buckets[key] = &rateBucket{
		count:   1,
		resetAt: now.Add(rl.window),
	}
	return true, 0
}

func (rl *rateLimiter) evictLocked(now time.Time) {
	for k, b := range rl.buckets {
		if now.After(b.resetAt) {
			delete(rl.buckets, k)
		}
	}
	if len(rl.buckets) < rl.maxBuckets {
		return
	}
	// Still full under active distributed flood: drop ~10% of buckets to stay strictly bounded.
	toDrop := rl.maxBuckets / 10
	if toDrop < 1 {
		toDrop = 1
	}
	for k := range rl.buckets {
		delete(rl.buckets, k)
		toDrop--
		if toDrop == 0 {
			break
		}
	}
}

func (rl *rateLimiter) gcLoop() {
	interval := rl.window
	if interval < 30*time.Second {
		interval = 30 * time.Second
	}
	if interval > 2*time.Minute {
		interval = 2 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			now := time.Now()
			rl.mu.Lock()
			for k, b := range rl.buckets {
				if now.After(b.resetAt) {
					delete(rl.buckets, k)
				}
			}
			rl.mu.Unlock()
		case <-rl.stopCh:
			return
		}
	}
}

func (rl *rateLimiter) Close() {
	if rl == nil {
		return
	}
	rl.once.Do(func() {
		close(rl.stopCh)
	})
}

// inflightLock prevents concurrent duplicate submission bursts for the same key.
type inflightLock struct {
	mu   sync.Mutex
	busy map[string]struct{}
}

func newInflightLock() *inflightLock {
	return &inflightLock{busy: make(map[string]struct{})}
}

func (l *inflightLock) TryAcquire(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, exists := l.busy[key]; exists {
		return false
	}
	l.busy[key] = struct{}{}
	return true
}

func (l *inflightLock) Release(key string) {
	l.mu.Lock()
	delete(l.busy, key)
	l.mu.Unlock()
}
