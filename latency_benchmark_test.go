package gorl

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
)

const latencyUnlimited = 1_000_000_000

// measureLatency times every call and reports percentiles next to ns/op. The clock read
// adds a few dozen ns per call, so compare in-memory results only with each other.
func measureLatency(b *testing.B, call func(i int) (allowed bool, err error), wantAllowed func(i int) bool) {
	b.Helper()
	samples := make([]time.Duration, b.N)
	b.ReportAllocs()
	b.ResetTimer()
	for i := range samples {
		start := time.Now()
		allowed, err := call(i)
		samples[i] = time.Since(start)
		if err != nil {
			b.Fatal(err)
		}
		if allowed != wantAllowed(i) {
			b.Fatalf("call %d: allowed = %v", i, allowed)
		}
	}
	b.StopTimer()

	slices.Sort(samples)
	for _, p := range []int{50, 95, 99} {
		b.ReportMetric(float64(samples[(len(samples)-1)*p/100]), fmt.Sprintf("p%d-ns", p))
	}
}

func always(allowed bool) func(int) bool { return func(int) bool { return allowed } }

func latencyKey(b *testing.B) string {
	return fmt.Sprintf("%s:%d", strings.ReplaceAll(b.Name(), "/", ":"), time.Now().UnixNano())
}

func newLatencyLimiter(b *testing.B, cfg core.Config) core.Limiter {
	b.Helper()
	cfg.Window = testWindow
	limiter, err := New(cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = limiter.Close() })
	return limiter
}

func benchmarkAllowed(b *testing.B, cfg core.Config) {
	cfg.Limit = latencyUnlimited
	limiter, ctx, key := newLatencyLimiter(b, cfg), context.Background(), latencyKey(b)
	if _, err := limiter.Allow(ctx, key); err != nil { // open the connection
		b.Fatal(err)
	}
	measureLatency(b, func(int) (bool, error) {
		res, err := limiter.Allow(ctx, key)
		return res.Allowed, err
	}, always(true))
}

func benchmarkDenied(b *testing.B, cfg core.Config) {
	cfg.Limit = 1
	limiter, ctx, key := newLatencyLimiter(b, cfg), context.Background(), latencyKey(b)
	for i := 0; i < 2; i++ { // use the quota, then let the first denial reach the backend
		if _, err := limiter.Allow(ctx, key); err != nil {
			b.Fatal(err)
		}
	}
	measureLatency(b, func(int) (bool, error) {
		res, err := limiter.Allow(ctx, key)
		return res.Allowed, err
	}, always(false))
}

// newAttackedLimiter limits "attack" to one request and nothing else.
func newAttackedLimiter(b *testing.B, cfg core.Config) core.ResourceLimiter {
	b.Helper()
	limiter, err := NewResourceLimiter(core.ResourceConfig{
		Strategy:       cfg.Strategy,
		RedisURL:       cfg.RedisURL,
		LocalDenyCache: cfg.LocalDenyCache,
		DefaultPolicy:  core.ResourcePolicy{Limit: latencyUnlimited, Window: testWindow},
		Resources:      map[string]core.ResourcePolicy{"attack": {Limit: 1, Window: testWindow}},
	})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = limiter.Close() })
	return limiter
}

// benchmarkMixed sends nine requests over the limit for every normal one.
func benchmarkMixed(b *testing.B, cfg core.Config) {
	limiter, ctx, key := newAttackedLimiter(b, cfg), context.Background(), latencyKey(b)
	for i := 0; i < 2; i++ {
		if _, err := limiter.AllowResource(ctx, "attack", key); err != nil {
			b.Fatal(err)
		}
	}
	normal := func(i int) bool { return i%10 == 0 }
	measureLatency(b, func(i int) (bool, error) {
		resource := "attack"
		if normal(i) {
			resource = "normal"
		}
		res, err := limiter.AllowResource(ctx, resource, key)
		return res.Allowed, err
	}, normal)
}

// benchmarkBystander measures only a well-behaved client while others, already over their
// limit, each send at most one request per millisecond.
func benchmarkBystander(b *testing.B, cfg core.Config, attackers int) {
	limiter, ctx, key := newAttackedLimiter(b, cfg), context.Background(), latencyKey(b)
	stop := make(chan struct{})
	var wg, ready sync.WaitGroup
	for i := 0; i < attackers; i++ {
		wg.Add(1)
		ready.Add(1)
		go func() {
			defer wg.Done()
			_, _ = limiter.AllowResource(ctx, "attack", key)
			_, _ = limiter.AllowResource(ctx, "attack", key)
			ready.Done()
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					_, _ = limiter.AllowResource(ctx, "attack", key)
				}
			}
		}()
	}
	ready.Wait()
	defer wg.Wait()
	defer close(stop)
	measureLatency(b, func(int) (bool, error) {
		res, err := limiter.AllowResource(ctx, "normal", key)
		return res.Allowed, err
	}, always(true))
}

// BenchmarkLatency_Redis compares LocalDenyCache off and on. Summarize with
// benchstat -col /cache; see the README for how to collect samples.
func BenchmarkLatency_Redis(b *testing.B) {
	url := os.Getenv("GORL_REDIS_URL")
	if url == "" {
		b.Skip("GORL_REDIS_URL not set")
	}
	traffic := []struct {
		name string
		run  func(*testing.B, core.Config)
	}{
		{"allowed", benchmarkAllowed},
		{"denied", benchmarkDenied},
		{"mixed", benchmarkMixed},
		{"bystander-16", func(b *testing.B, cfg core.Config) { benchmarkBystander(b, cfg, 16) }},
		{"bystander-64", func(b *testing.B, cfg core.Config) { benchmarkBystander(b, cfg, 64) }},
	}
	for _, strategy := range allStrategies {
		for _, tr := range traffic {
			for _, cache := range []string{"off", "on"} {
				b.Run(fmt.Sprintf("algo=%s/traffic=%s/cache=%s", strategy, tr.name, cache), func(b *testing.B) {
					tr.run(b, core.Config{Strategy: strategy, RedisURL: url, LocalDenyCache: cache == "on"})
				})
			}
		}
	}
}

func BenchmarkLatency_InMemory(b *testing.B) {
	for _, strategy := range allStrategies {
		b.Run(fmt.Sprintf("algo=%s/traffic=allowed", strategy), func(b *testing.B) {
			benchmarkAllowed(b, core.Config{Strategy: strategy})
		})
		b.Run(fmt.Sprintf("algo=%s/traffic=denied", strategy), func(b *testing.B) {
			benchmarkDenied(b, core.Config{Strategy: strategy})
		})
	}
}
