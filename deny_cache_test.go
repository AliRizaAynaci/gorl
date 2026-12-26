package gorl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/storage/inmem"
	redisstore "github.com/AliRizaAynaci/gorl/v2/storage/redis"
)

// scriptedLimiter returns a fixed result and counts how often it is asked.
type scriptedLimiter struct {
	res   core.Result
	err   error
	calls atomic.Int64
}

func (l *scriptedLimiter) Allow(context.Context, string) (core.Result, error) {
	l.calls.Add(1)
	return l.res, l.err
}
func (l *scriptedLimiter) Close() error { return nil }

func newTestDenyCache(t *testing.T, next core.Limiter, metrics core.MetricsCollector) *denyCache {
	t.Helper()
	d := &denyCache{next: next, store: inmem.NewInMemoryStore(), limit: 7, metrics: metrics}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestDenyCache_ServesDenialUntilRetryAfter(t *testing.T) {
	const retryAfter = 300 * time.Millisecond
	next := &scriptedLimiter{res: core.Result{Limit: 7, RetryAfter: retryAfter, Reset: time.Minute}}
	metrics := &recordingMetrics{}
	d := newTestDenyCache(t, next, metrics)
	ctx := context.Background()

	start := time.Now()
	_, _ = d.Allow(ctx, "k")
	time.Sleep(20 * time.Millisecond)
	res, err := d.Allow(ctx, "k")
	if err != nil || res.Allowed || next.calls.Load() != 1 {
		t.Fatalf("got (%+v, %v) after %d backend calls, want a cached denial", res, err, next.calls.Load())
	}
	if res.Limit != 7 || res.RetryAfter <= 0 || res.RetryAfter > retryAfter-20*time.Millisecond ||
		res.Reset <= 59*time.Second || res.Reset >= time.Minute {
		t.Fatalf("cached result does not count down: %+v", res)
	}
	if got := metrics.denies.Load(); got != 1 {
		t.Fatalf("denies recorded by the cache = %d, want 1", got)
	}

	if _, _ = d.Allow(ctx, "other"); next.calls.Load() != 2 {
		t.Fatal("another key must reach the backend")
	}

	time.Sleep(time.Until(start.Add(retryAfter + 20*time.Millisecond)))
	next.res = core.Result{Allowed: true}
	if res, _ := d.Allow(ctx, "k"); !res.Allowed || next.calls.Load() != 3 {
		t.Fatal("the backend must be asked again once RetryAfter has passed")
	}
}

func TestDenyCache_CachesOnlyBackendDenials(t *testing.T) {
	tests := map[string]*scriptedLimiter{
		"allowed":        {res: core.Result{Allowed: true, RetryAfter: time.Minute}},
		"error":          {res: core.Result{RetryAfter: time.Minute}, err: errors.New("down")},
		"no retry after": {res: core.Result{}},
	}
	for name, next := range tests {
		t.Run(name, func(t *testing.T) {
			d := newTestDenyCache(t, next, &core.NoopMetrics{})
			for i := 0; i < 3; i++ {
				if _, err := d.Allow(context.Background(), "k"); !errors.Is(err, next.err) {
					t.Fatalf("err = %v, want %v", err, next.err)
				}
			}
			if got := next.calls.Load(); got != 3 {
				t.Fatalf("backend calls = %d, want 3", got)
			}
		})
	}
}

// Both local layers at once: a denial made by the fallback must not outlive the outage.
func TestDenyCache_DoesNotCacheFallbackDenials(t *testing.T) {
	store := &flakyStore{Storage: inmem.NewInMemoryStore()}
	limiter, err := NewWithStore(core.Config{
		Strategy: core.FixedWindow, Limit: 1, Window: time.Hour, LocalFallback: true, LocalDenyCache: true,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	defer limiter.Close()
	ctx := context.Background()

	store.down.Store(true)
	_, _ = limiter.Allow(ctx, "k")
	if res, _ := limiter.Allow(ctx, "k"); res.Allowed {
		t.Fatal("fallback should deny the second request")
	}
	store.down.Store(false)
	if res, err := limiter.Allow(ctx, "k"); err != nil || !res.Allowed {
		t.Fatalf("got (%v, %v), want the recovered backend to allow", res.Allowed, err)
	}
}

func TestDenyCache_ConcurrentResources(t *testing.T) {
	store := &flakyStore{Storage: inmem.NewInMemoryStore()}
	limiter, err := NewResourceLimiterWithStore(core.ResourceConfig{
		Strategy:       core.FixedWindow,
		DefaultPolicy:  core.ResourcePolicy{Limit: 5, Window: time.Hour},
		Resources:      map[string]core.ResourcePolicy{"login": {Limit: 2, Window: time.Hour}},
		LocalDenyCache: true,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	defer limiter.Close()

	var login, other atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if res, _ := limiter.AllowResource(context.Background(), "login", "k"); res.Allowed {
					login.Add(1)
				}
				if res, _ := limiter.AllowResource(context.Background(), "other", "k"); res.Allowed {
					other.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if login.Load() != 2 || other.Load() != 5 {
		t.Fatalf("allowed login/other = %d/%d, want 2/5", login.Load(), other.Load())
	}
	// 2000 requests; at most the allowed ones plus one in-flight denial per goroutine and resource.
	if got := store.calls.Load(); got > 7+2*20 {
		t.Fatalf("backend calls = %d, want at most 47", got)
	}
}

// Against real Redis: with the cache on, exactly as many requests pass as with it off.
func TestDenyCache_KeepsLimitOnRedis(t *testing.T) {
	url := os.Getenv("GORL_REDIS_URL")
	if url == "" {
		t.Skip("GORL_REDIS_URL not set")
	}
	for _, strategy := range allStrategies {
		t.Run(string(strategy), func(t *testing.T) {
			limiter, err := New(core.Config{
				Strategy: strategy, Limit: 2, Window: time.Hour, RedisURL: url, LocalDenyCache: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer limiter.Close()
			key := fmt.Sprintf("%s:%d", t.Name(), time.Now().UnixNano())
			allow := func() (core.Result, error) { return limiter.Allow(context.Background(), key) }
			assertTwoAllowedThenDenied(t, allow)
			if res, err := allow(); err != nil || res.Allowed || res.RetryAfter <= 0 {
				t.Fatalf("got (%+v, %v), want a denial with RetryAfter", res, err)
			}
		})
	}
}

func BenchmarkRedisDenied(b *testing.B) {
	url := os.Getenv("GORL_REDIS_URL")
	if url == "" {
		b.Skip("GORL_REDIS_URL not set")
	}
	for _, cached := range []bool{false, true} {
		b.Run(fmt.Sprintf("LocalDenyCache=%v", cached), func(b *testing.B) {
			store, err := redisstore.NewRedisStore(url)
			if err != nil {
				b.Fatal(err)
			}
			limiter, err := NewWithStore(core.Config{
				Strategy: core.SlidingWindow, Limit: 1, Window: time.Hour, LocalDenyCache: cached,
			}, store)
			if err != nil {
				b.Fatal(err)
			}
			defer limiter.Close()
			ctx, key := context.Background(), fmt.Sprintf("bench:%d", time.Now().UnixNano())
			_, _ = limiter.Allow(ctx, key)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if res, err := limiter.Allow(ctx, key); err != nil || res.Allowed {
					b.Fatalf("got (%v, %v), want denied", res.Allowed, err)
				}
			}
		})
	}
}
