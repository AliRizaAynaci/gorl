package gorl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/storage"
	"github.com/AliRizaAynaci/gorl/v2/storage/inmem"
	redisstore "github.com/AliRizaAynaci/gorl/v2/storage/redis"
	goredis "github.com/redis/go-redis/v9"
)

var allStrategies = []core.StrategyType{
	core.FixedWindow,
	core.SlidingWindow,
	core.TokenBucket,
	core.LeakyBucket,
}

func TestWithStore_RejectsInvalidInput(t *testing.T) {
	store := inmem.NewInMemoryStore()
	defer store.Close()

	tests := []struct {
		name     string
		strategy core.StrategyType
		limit    int
		redisURL string
		store    storage.Storage
		want     error
	}{
		{"nil store", core.FixedWindow, 1, "", nil, core.ErrConfigInvalid},
		{"store and url", core.FixedWindow, 1, "redis://localhost", store, core.ErrConfigInvalid},
		{"invalid limit", core.FixedWindow, 0, "", store, core.ErrConfigInvalid},
		{"unknown strategy", "unknown", 1, "", store, core.ErrUnknownStrategy},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewWithStore(core.Config{
				Strategy: tc.strategy, Limit: tc.limit, Window: time.Minute, RedisURL: tc.redisURL,
			}, tc.store)
			if !errors.Is(err, tc.want) {
				t.Errorf("NewWithStore err = %v, want %v", err, tc.want)
			}
			_, err = NewResourceLimiterWithStore(core.ResourceConfig{
				Strategy:      tc.strategy,
				DefaultPolicy: core.ResourcePolicy{Limit: tc.limit, Window: time.Minute},
				RedisURL:      tc.redisURL,
			}, tc.store)
			if !errors.Is(err, tc.want) {
				t.Errorf("NewResourceLimiterWithStore err = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestWithStore_ProvidedRedisClient covers a single node through GORL_REDIS_URL and,
// when GORL_REDIS_CLUSTER_ADDRS (comma-separated) is set, a Redis Cluster.
func TestWithStore_ProvidedRedisClient(t *testing.T) {
	clients := map[string]func(t *testing.T) goredis.UniversalClient{
		"single": func(t *testing.T) goredis.UniversalClient {
			url := os.Getenv("GORL_REDIS_URL")
			if url == "" {
				t.Skip("GORL_REDIS_URL not set")
			}
			opt, err := goredis.ParseURL(url)
			if err != nil {
				t.Fatal(err)
			}
			return goredis.NewClient(opt)
		},
		"cluster": func(t *testing.T) goredis.UniversalClient {
			addrs := os.Getenv("GORL_REDIS_CLUSTER_ADDRS")
			if addrs == "" {
				t.Skip("GORL_REDIS_CLUSTER_ADDRS not set")
			}
			return goredis.NewClusterClient(&goredis.ClusterOptions{Addrs: strings.Split(addrs, ",")})
		},
	}

	for name, newClient := range clients {
		t.Run(name, func(t *testing.T) {
			client := newClient(t)
			defer client.Close()
			ctx := context.Background()

			for _, strategy := range allStrategies {
				t.Run(string(strategy), func(t *testing.T) {
					store, err := redisstore.NewRedisStoreFromClient(client)
					if err != nil {
						t.Fatal(err)
					}
					policy := core.ResourcePolicy{Limit: 2, Window: testWindow}
					limiter, err := NewWithStore(core.Config{
						Strategy: strategy, Limit: policy.Limit, Window: policy.Window,
					}, store)
					if err != nil {
						t.Fatal(err)
					}
					resources, err := NewResourceLimiterWithStore(core.ResourceConfig{
						Strategy: strategy, DefaultPolicy: policy,
					}, store)
					if err != nil {
						t.Fatal(err)
					}

					// Several keys, so a cluster run reaches more than one slot.
					for i := 0; i < 10; i++ {
						key := fmt.Sprintf("%s:%d:%d", t.Name(), time.Now().UnixNano(), i)
						assertTwoAllowedThenDenied(t, func() (core.Result, error) { return limiter.Allow(ctx, key) })
						assertTwoAllowedThenDenied(t, func() (core.Result, error) {
							return resources.AllowResource(ctx, "login", key)
						})
					}

					// Keys that could leave the hash tag empty and spread one key's state over several slots.
					// The empty key is fixed and may hold state from an earlier run, so only its error is checked.
					if _, err := limiter.Allow(ctx, ""); err != nil {
						t.Fatalf("empty key: %v", err)
					}
					braceKey := fmt.Sprintf("}%s:%d", t.Name(), time.Now().UnixNano())
					assertTwoAllowedThenDenied(t, func() (core.Result, error) { return limiter.Allow(ctx, braceKey) })

					if err := errors.Join(limiter.Close(), resources.Close()); err != nil {
						t.Fatal(err)
					}
					if err := client.Ping(ctx).Err(); err != nil {
						t.Fatalf("provided client must stay open after Close: %v", err)
					}
				})
			}
		})
	}
}

func assertTwoAllowedThenDenied(t *testing.T, allow func() (core.Result, error)) {
	t.Helper()
	for i, want := range []bool{true, true, false} {
		res, err := allow()
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		if res.Allowed != want {
			t.Fatalf("request %d: allowed = %v, want %v", i+1, res.Allowed, want)
		}
	}
}
