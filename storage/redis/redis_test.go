package redis

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

func TestNewRedisStore_InvalidURL(t *testing.T) {
	if _, err := NewRedisStore("://bad-url"); err == nil {
		t.Fatal("expected error for invalid redis URL")
	}
}

func TestNewRedisStore_Unreachable(t *testing.T) {
	// Port 1 is reserved and fails immediately with connection refused.
	if _, err := NewRedisStore("redis://127.0.0.1:1/0?dial_timeout=100ms"); err == nil {
		t.Fatal("expected error for unreachable redis server")
	}
}

func TestTTLMilliseconds(t *testing.T) {
	tests := []struct {
		name string
		ttl  time.Duration
		want int64
	}{
		{name: "negative", ttl: -5 * time.Second, want: 1},
		{name: "zero", ttl: 0, want: 1},
		{name: "sub-millisecond", ttl: 500 * time.Microsecond, want: 1},
		{name: "one millisecond", ttl: time.Millisecond, want: 1},
		{name: "five seconds", ttl: 5 * time.Second, want: 5000},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ttlMilliseconds(tc.ttl); got != tc.want {
				t.Fatalf("ttlMilliseconds(%v) = %d, want %d", tc.ttl, got, tc.want)
			}
		})
	}
}

func TestAsInt64(t *testing.T) {
	tests := []struct {
		name    string
		in      interface{}
		want    int64
		wantErr bool
	}{
		{name: "nil", in: nil, want: 0},
		{name: "int64", in: int64(42), want: 42},
		{name: "float64", in: float64(7.9), want: 7},
		{name: "string int", in: "123", want: 123},
		{name: "string float", in: "12.75", want: 12},
		{name: "bytes int", in: []byte("99"), want: 99},
		{name: "bytes float", in: []byte("3.5"), want: 3},
		{name: "invalid string", in: "abc", wantErr: true},
		{name: "invalid float string", in: "1.2.3", wantErr: true},
		{name: "unsupported type", in: true, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := asInt64(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %#v, got %d", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %#v: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("asInt64(%#v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestRunScript_UnknownScript(t *testing.T) {
	s := &RedisStore{}
	if _, err := s.EvalScript(context.Background(), "does_not_exist", []string{"k"}); err == nil {
		t.Fatal("expected error for unknown script")
	}
}

func TestRedisStore_Integration(t *testing.T) {
	redisURL := os.Getenv("GORL_REDIS_URL")
	if redisURL == "" {
		t.Skip("GORL_REDIS_URL not set; skipping Redis store integration test")
	}

	raw, err := NewRedisStore(redisURL)
	if err != nil {
		t.Fatalf("NewRedisStore failed: %v", err)
	}
	store := raw.(*RedisStore)
	defer store.Close()

	if store.Client() == nil {
		t.Fatal("expected non-nil go-redis client")
	}

	ctx := context.Background()
	prefix := fmt.Sprintf("gorl:test:store:%d", time.Now().UnixNano())

	// Missing key returns 0 without error.
	got, err := store.Get(ctx, prefix+":missing")
	if err != nil || got != 0 {
		t.Fatalf("Get missing = (%v, %v), want (0, nil)", got, err)
	}

	// Set & Get round-trip.
	if err := store.Set(ctx, prefix+":val", 42.5, 5*time.Second); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	got, err = store.Get(ctx, prefix+":val")
	if err != nil || got != 42.5 {
		t.Fatalf("Get set value = (%v, %v), want (42.5, nil)", got, err)
	}

	// Non-numeric value returns parse error.
	if err := store.Client().Set(ctx, prefix+":nan", "not-a-number", 5*time.Second).Err(); err != nil {
		t.Fatalf("client Set failed: %v", err)
	}
	if _, err := store.Get(ctx, prefix+":nan"); err == nil {
		t.Fatal("expected parse error for non-numeric stored value")
	}

	// Incr increments atomically.
	n1, err := store.Incr(ctx, prefix+":cnt", 5*time.Second)
	if err != nil || n1 != 1 {
		t.Fatalf("first Incr = (%v, %v), want (1, nil)", n1, err)
	}
	n2, err := store.Incr(ctx, prefix+":cnt", 5*time.Second)
	if err != nil || n2 != 2 {
		t.Fatalf("second Incr = (%v, %v), want (2, nil)", n2, err)
	}

	// EvalScript returning scalar (incr_with_ttl) triggers non-slice error path.
	if _, err := store.EvalScript(ctx, scriptIncrWithTTL, []string{prefix + ":cnt"}, 5000); err == nil {
		t.Fatal("expected error when EvalScript receives non-array Lua result")
	}
}

func newTestStore(t *testing.T) *RedisStore {
	t.Helper()
	url := os.Getenv("GORL_REDIS_URL")
	if url == "" {
		url = "redis://127.0.0.1:6379/0"
	}
	store, err := NewRedisStore(url)
	if err != nil {
		t.Skipf("skipping redis tests: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store.(*RedisStore)
}

// testKey returns a key unique to this run and deletes it afterwards.
func testKey(t *testing.T, s *RedisStore) string {
	t.Helper()
	key := fmt.Sprintf("gorl:test:%s:%d", t.Name(), time.Now().UnixNano())
	t.Cleanup(func() { s.Client().Del(context.Background(), key) })
	return key
}

func TestRedisStore_IncrCountsAndSetsTTL(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	key := testKey(t, s)

	for want := 1.0; want <= 3; want++ {
		if got, err := s.Incr(ctx, key, time.Minute); err != nil || got != want {
			t.Fatalf("got (%v, %v), want (%v, nil)", got, err, want)
		}
	}
	if ttl := s.Client().PTTL(ctx, key).Val(); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("ttl = %v, want within (0, 1m]", ttl)
	}
}

func TestRedisStore_IncrRejectsWrongKeyType(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	key := testKey(t, s)
	if err := s.Client().LPush(ctx, key, "x").Err(); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Incr(ctx, key, time.Minute); err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Fatalf("err = %v, want WRONGTYPE", err)
	}
}

func TestRedisStore_EvalScript(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()

	if _, err := s.EvalScript(ctx, "nope", nil); err == nil || !strings.Contains(err.Error(), "unknown redis script") {
		t.Errorf("unknown script: err = %v", err)
	}

	tokens, refill := testKey(t, s)+":tokens", testKey(t, s)+":refill"
	t.Cleanup(func() { s.Client().Del(context.Background(), tokens, refill) })
	got, err := s.EvalScript(ctx, scriptTokenBucket, []string{tokens, refill},
		5, time.Now().UnixMicro(), time.Second.Microseconds(), 5000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0] != 1 || got[1] != 4 {
		t.Fatalf("token bucket result = %v, want allowed with 4 remaining", got)
	}
}

func TestRedisStore_ClosedClientReturnsErrors(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Get(ctx, "k"); err == nil {
		t.Error("Get: expected error")
	}
	if err := s.Set(ctx, "k", 1, time.Second); err == nil {
		t.Error("Set: expected error")
	}
	if _, err := s.Incr(ctx, "k", time.Second); err == nil {
		t.Error("Incr: expected error")
	}
	if _, err := s.EvalScript(ctx, scriptTokenBucket, []string{"a", "b"}); err == nil {
		t.Error("EvalScript: expected error")
	}
}

func TestNewRedisStoreFromClient(t *testing.T) {
	if _, err := NewRedisStoreFromClient(nil); err == nil {
		t.Fatal("expected error for nil client")
	}

	cluster := goredis.NewClusterClient(&goredis.ClusterOptions{Addrs: []string{"127.0.0.1:1"}})
	defer cluster.Close()
	store, err := NewRedisStoreFromClient(cluster)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.(*RedisStore).Client(); got != nil {
		t.Fatalf("Client() = %v, want nil for a cluster client", got)
	}
}
