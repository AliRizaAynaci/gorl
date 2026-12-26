package gorl

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/storage/inmem"
)

// testWindow is long because fixed windows align to the clock: with an hour, a test that
// runs across the top of the hour sees its counter restart.
const testWindow = 1000 * time.Hour

// stallableProxy forwards to a real Redis and can freeze all traffic, which is what
// a hung Redis looks like: connections stay open and nothing answers.
type stallableProxy struct {
	url  string
	gate sync.RWMutex // held for writing while stalled
}

func (p *stallableProxy) stall()  { p.gate.Lock() }
func (p *stallableProxy) resume() { p.gate.Unlock() }

func startStallableProxy(t *testing.T) *stallableProxy {
	t.Helper()
	target := os.Getenv("GORL_REDIS_URL")
	if target == "" {
		t.Skip("GORL_REDIS_URL not set")
	}
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	upstream := u.Host
	u.Host = ln.Addr().String()
	p := &stallableProxy{url: u.String()}
	pipe := func(dst, src net.Conn) {
		defer dst.Close()
		defer src.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				p.gate.RLock()
				_, werr := dst.Write(buf[:n])
				p.gate.RUnlock()
				if werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", upstream)
			if err != nil {
				client.Close()
				continue
			}
			go pipe(server, client)
			go pipe(client, server)
		}
	}()
	return p
}

// TestSpec_OutageLifecycle walks two replicas with both local layers through a healthy
// Redis, a hung one, and its recovery.
func TestSpec_OutageLifecycle(t *testing.T) {
	const limit = 3
	for _, strategy := range allStrategies {
		t.Run(string(strategy), func(t *testing.T) {
			t.Parallel()
			proxy := startStallableProxy(t)
			var replicas [2]core.Limiter
			for i := range replicas {
				limiter, err := New(core.Config{
					Strategy: strategy, Limit: limit, Window: testWindow,
					RedisURL: proxy.url, LocalFallback: true, LocalDenyCache: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer limiter.Close()
				replicas[i] = limiter
			}

			run := time.Now().UnixNano()
			allow := func(replica int, user string) (bool, time.Duration) {
				t.Helper()
				start := time.Now()
				res, err := replicas[replica].Allow(context.Background(), fmt.Sprintf("%s:%s:%d", t.Name(), user, run))
				if err != nil {
					t.Fatalf("replica %d, %s: %v", replica, user, err)
				}
				return res.Allowed, time.Since(start)
			}
			allowedAcrossReplicas := func(user string, requests int) (n int) {
				t.Helper()
				for i := 0; i < requests; i++ {
					if ok, _ := allow(i%2, user); ok {
						n++
					}
				}
				return n
			}

			// Healthy: the replicas share one exact limit.
			if got := allowedAcrossReplicas("abuser", 10); got != limit {
				t.Fatalf("healthy: %d allowed across replicas, want exactly %d", got, limit)
			}

			proxy.stall()
			// Hung: the abuser stays denied and does not wait for Redis. It keeps sending
			// between other users' requests, which must not hide the outage.
			for replica := range replicas {
				for i := 0; i < breakerThreshold; i++ {
					if ok, took := allow(replica, "abuser"); ok || took > fallbackTimeout/2 {
						t.Errorf("hung: abuser got (allowed %v) after %v, want an instant denial", ok, took)
					}
					allow(replica, fmt.Sprintf("bystander-%d", i))
				}
				if _, took := allow(replica, "after-threshold"); took > fallbackTimeout/2 {
					t.Errorf("hung: replica %d still waits %v for Redis after %d failures", replica, took, breakerThreshold)
				}
			}
			// Local counting still limits: at most limit per replica.
			if got := allowedAcrossReplicas("local-user", 20); got != limit*len(replicas) {
				t.Errorf("hung: %d allowed, want %d (limit x replicas)", got, limit*len(replicas))
			}
			proxy.resume()

			// Recovered: one probe per replica closes the breaker and the limit is shared again.
			time.Sleep(breakerCooldown + 50*time.Millisecond)
			if got := allowedAcrossReplicas("fresh-user", 10); got != limit {
				t.Errorf("recovered: %d allowed across replicas, want exactly %d", got, limit)
			}
		})
	}
}

// TestSpec_CachedDenialMatchesRedis asks Redis directly after every cached denial.
// Redis must agree, and must allow again once RetryAfter has passed.
func TestSpec_CachedDenialMatchesRedis(t *testing.T) {
	url := os.Getenv("GORL_REDIS_URL")
	if url == "" {
		t.Skip("GORL_REDIS_URL not set")
	}
	for _, strategy := range allStrategies {
		t.Run(string(strategy), func(t *testing.T) {
			t.Parallel()
			cfg := core.Config{Strategy: strategy, Limit: 5, Window: time.Second, RedisURL: url}
			direct, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer direct.Close()
			cfg.LocalDenyCache = true
			cached, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer cached.Close()

			ctx, key := context.Background(), fmt.Sprintf("%s:%d", t.Name(), time.Now().UnixNano())
			var denials, allowedAgain int
			for deadline := time.Now().Add(2500 * time.Millisecond); time.Now().Before(deadline); {
				start := time.Now()
				res, err := cached.Allow(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				if res.Allowed {
					if denials > 0 {
						allowedAgain++
					}
					continue
				}
				denials++
				got, err := direct.Allow(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				// Only comparable if Redis answered before the announced RetryAfter was over.
				if got.Allowed && time.Since(start) < res.RetryAfter {
					t.Fatalf("cache denied for another %v but Redis allows", res.RetryAfter)
				}
			}
			if denials == 0 || allowedAgain == 0 {
				t.Fatalf("denials = %d, allowed after a denial = %d; want both above zero", denials, allowedAgain)
			}
		})
	}
}

// A denial served from memory never reached the backend, so it must not count as proof
// that the backend works.
func TestSpec_CachedDenialDoesNotHideOutage(t *testing.T) {
	store := &flakyStore{Storage: inmem.NewInMemoryStore()}
	limiter, err := NewWithStore(core.Config{
		Strategy: core.FixedWindow, Limit: 1, Window: testWindow, LocalFallback: true, LocalDenyCache: true,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	defer limiter.Close()
	ctx := context.Background()
	_, _ = limiter.Allow(ctx, "abuser")
	_, _ = limiter.Allow(ctx, "abuser") // denied by the backend, now cached

	store.down.Store(true)
	before := store.calls.Load()
	for i := 0; i < 100; i++ {
		if res, err := limiter.Allow(ctx, "abuser"); err != nil || res.Allowed {
			t.Fatalf("abuser got (%v, %v) during the outage, want denied", res.Allowed, err)
		}
		_, _ = limiter.Allow(ctx, fmt.Sprintf("user-%d", i))
	}
	if got := store.calls.Load() - before; got != breakerThreshold {
		t.Fatalf("backend calls during the outage = %d, want %d", got, breakerThreshold)
	}
}
