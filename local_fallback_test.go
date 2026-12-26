package gorl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/storage"
	"github.com/AliRizaAynaci/gorl/v2/storage/inmem"
)

// startStalledRedis accepts connections and answers PING, but never answers a script call.
func startStalledRedis(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveStalledRedis(conn)
		}
	}()
	return "redis://" + ln.Addr().String() + "/0"
}

func serveStalledRedis(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		header, err := r.ReadString('\n')
		if err != nil {
			return
		}
		n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(header, "*")))
		args := make([]string, n)
		for i := range args {
			size, err := r.ReadString('\n')
			if err != nil {
				return
			}
			length, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(size, "$")))
			buf := make([]byte, length+2)
			if _, err := io.ReadFull(r, buf); err != nil {
				return
			}
			args[i] = strings.ToUpper(string(buf[:length]))
		}
		switch args[0] {
		case "PING":
			fmt.Fprint(conn, "+PONG\r\n")
		case "EVALSHA", "EVAL":
			// stalled: no reply
		default:
			fmt.Fprint(conn, "-ERR unknown command\r\n")
		}
	}
}

type recordingMetrics struct {
	allows, denies, errors atomic.Int64
}

func (m *recordingMetrics) IncAllow()                    { m.allows.Add(1) }
func (m *recordingMetrics) IncDeny()                     { m.denies.Add(1) }
func (m *recordingMetrics) IncError()                    { m.errors.Add(1) }
func (m *recordingMetrics) ObserveLatency(time.Duration) {}

func TestStalledRedis_ContextDeadlineBoundsAllow(t *testing.T) {
	url := startStalledRedis(t)
	for _, failOpen := range []bool{true, false} {
		t.Run(fmt.Sprintf("failOpen=%v", failOpen), func(t *testing.T) {
			metrics := &recordingMetrics{}
			limiter, err := New(core.Config{
				Strategy: core.TokenBucket, Limit: 1, Window: testWindow,
				RedisURL: url, FailOpen: failOpen, Metrics: metrics,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer limiter.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			start := time.Now()
			res, err := limiter.Allow(ctx, "k")
			// go-redis would wait at least its 3s read timeout without the deadline.
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("Allow took %v with a 50ms deadline", elapsed)
			}
			if res.Allowed != failOpen || (err == nil) != failOpen {
				t.Fatalf("got (allowed %v, err %v) with FailOpen=%v", res.Allowed, err, failOpen)
			}
			if got := metrics.errors.Load(); got != 1 {
				t.Fatalf("backend errors = %d, want 1", got)
			}
		})
	}
}

func TestLocalFallback_StalledRedis(t *testing.T) {
	url := startStalledRedis(t)
	for _, strategy := range allStrategies {
		t.Run(string(strategy), func(t *testing.T) {
			t.Parallel()
			metrics := &recordingMetrics{}
			limiter, err := New(core.Config{
				Strategy: strategy, Limit: 2, Window: testWindow,
				RedisURL: url, LocalFallback: true, Metrics: metrics,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer limiter.Close()

			start := time.Now()
			assertTwoAllowedThenDenied(t, func() (core.Result, error) {
				return limiter.Allow(context.Background(), "k")
			})
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("three requests took %v, want about %v", elapsed, 3*fallbackTimeout)
			}
			if a, d, e := metrics.allows.Load(), metrics.denies.Load(), metrics.errors.Load(); a != 2 || d != 1 || e != 3 {
				t.Fatalf("allow/deny/error = %d/%d/%d, want 2/1/3", a, d, e)
			}
		})
	}
}

// flakyStore is a remote backend that can be switched off and counts its calls.
type flakyStore struct {
	storage.Storage
	down  atomic.Bool
	calls atomic.Int64
}

func (s *flakyStore) Incr(ctx context.Context, key string, ttl time.Duration) (float64, error) {
	s.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if s.down.Load() {
		return 0, core.ErrBackendUnavailable
	}
	return s.Storage.Incr(ctx, key, ttl)
}

func TestLocalFallback_StopsAskingThenRecovers(t *testing.T) {
	store := &flakyStore{Storage: inmem.NewInMemoryStore()}
	limiter, err := NewResourceLimiterWithStore(core.ResourceConfig{
		Strategy:      core.FixedWindow,
		DefaultPolicy: core.ResourcePolicy{Limit: 1000, Window: testWindow},
		Resources:     map[string]core.ResourcePolicy{"login": {Limit: 1000, Window: testWindow}},
		LocalFallback: true,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	defer limiter.Close()
	ctx := context.Background()
	allow := func(resource string) {
		t.Helper()
		if res, err := limiter.AllowResource(ctx, resource, "k"); err != nil || !res.Allowed {
			t.Fatalf("got (%v, %v), want allowed", res.Allowed, err)
		}
	}

	store.down.Store(true)
	for i := 0; i < 20; i++ {
		allow("login")
		allow("other") // resources share the breaker
	}
	if got := store.calls.Load(); got != breakerThreshold {
		t.Fatalf("backend calls while down = %d, want %d", got, breakerThreshold)
	}

	store.down.Store(false)
	time.Sleep(breakerCooldown + 50*time.Millisecond)
	for i := 0; i < 3; i++ {
		allow("login")
	}
	if got := store.calls.Load(); got != breakerThreshold+3 {
		t.Fatalf("backend calls after recovery = %d, want %d", got, breakerThreshold+3)
	}
}

func TestLocalFallback_CallerCannotOpenBreaker(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()

	for name, ctx := range map[string]context.Context{"canceled": canceled, "expired": expired} {
		t.Run(name, func(t *testing.T) {
			store := &flakyStore{Storage: inmem.NewInMemoryStore()}
			limiter, err := NewWithStore(core.Config{
				Strategy: core.FixedWindow, Limit: 1, Window: testWindow, LocalFallback: true,
			}, store)
			if err != nil {
				t.Fatal(err)
			}
			defer limiter.Close()

			for i := 0; i < breakerThreshold+1; i++ {
				if _, err := limiter.Allow(ctx, "k"); !errors.Is(err, ctx.Err()) {
					t.Fatalf("err = %v, want %v", err, ctx.Err())
				}
			}
			before := store.calls.Load()
			if _, err := limiter.Allow(context.Background(), "k"); err != nil {
				t.Fatal(err)
			}
			if store.calls.Load() != before+1 {
				t.Fatal("caller-side failures opened the breaker")
			}

			// Open the breaker, let the cooldown pass, and waste the probe from the caller side.
			breaker := limiter.(*fallbackLimiter).breaker
			for i := 0; i < breakerThreshold; i++ {
				breaker.recordFailure(breaker.now() - breakerCooldown)
			}
			_, _ = limiter.Allow(ctx, "k")
			before = store.calls.Load()
			_, _ = limiter.Allow(context.Background(), "k")
			if store.calls.Load() != before+1 {
				t.Fatal("a caller-side failure used up the recovery probe")
			}
		})
	}
}

// Deadlines of the recommended length must still open the breaker when Redis stalls.
func TestLocalFallback_ShortDeadlinesOpenBreakerOnStall(t *testing.T) {
	limiter, err := New(core.Config{
		Strategy: core.TokenBucket, Limit: 100, Window: testWindow, RedisURL: startStalledRedis(t), LocalFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer limiter.Close()
	for i := 0; i < breakerThreshold; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		if res, err := limiter.Allow(ctx, "k"); err != nil || !res.Allowed {
			t.Fatalf("got (%v, %v), want a local decision", res.Allowed, err)
		}
		cancel()
	}
	if breaker := limiter.(*fallbackLimiter).breaker; breaker.tryAcquire(breaker.now()) {
		t.Fatal("breaker is still closed")
	}
}

func TestCircuitBreaker_SingleProbePerCooldown(t *testing.T) {
	b := newCircuitBreaker()
	for i := 0; i < breakerThreshold; i++ {
		if !b.tryAcquire(0) {
			t.Fatalf("breaker opened after %d failures", i)
		}
		b.recordFailure(0)
	}
	if b.tryAcquire(breakerCooldown - 1) {
		t.Fatal("open breaker let a call through before the cooldown")
	}

	var acquired atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b.tryAcquire(breakerCooldown) {
				acquired.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := acquired.Load(); got != 1 {
		t.Fatalf("probes = %d, want 1", got)
	}

	b.recordFailure(breakerCooldown)
	if b.tryAcquire(2*breakerCooldown - 1) {
		t.Fatal("failed probe must restart the cooldown")
	}
	b.recordSuccess()
	if !b.tryAcquire(0) {
		t.Fatal("success must close the breaker")
	}
}

func TestLocalFallback_ConflictsWithFailOpen(t *testing.T) {
	_, err := New(core.Config{
		Strategy: core.FixedWindow, Limit: 1, Window: time.Second, FailOpen: true, LocalFallback: true,
	})
	if !errors.Is(err, core.ErrConfigInvalid) {
		t.Errorf("New err = %v, want ErrConfigInvalid", err)
	}
	_, err = NewResourceLimiter(core.ResourceConfig{
		Strategy: core.FixedWindow, DefaultPolicy: core.ResourcePolicy{Limit: 1, Window: time.Second},
		FailOpen: true, LocalFallback: true,
	})
	if !errors.Is(err, core.ErrConfigInvalid) {
		t.Errorf("NewResourceLimiter err = %v, want ErrConfigInvalid", err)
	}
}

func TestLocalFallback_SkippedForInMemoryBackend(t *testing.T) {
	limiter, err := New(core.Config{
		Strategy: core.FixedWindow, Limit: 1, Window: time.Second, LocalFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer limiter.Close()
	if _, wrapped := limiter.(*fallbackLimiter); wrapped {
		t.Fatal("in-memory backend must not get a fallback layer")
	}
}
