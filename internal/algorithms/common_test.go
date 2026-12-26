package algorithms

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/storage"
)

// TestFailOpenHandler_NoError verifies that the failOpenHandler helper returns 'false' for done
// when there is no error, allowing normal flow to continue.
func TestFailOpenHandler_NoError(t *testing.T) {
	m := &core.NoopMetrics{}
	_, _, done := failOpenHandler(time.Now(), nil, true, m, 10)
	if done {
		t.Fatal("should not be done when no error")
	}
}

// TestFailOpenHandler_ErrorFailOpen validates that when an error occurs and FailOpen is true,
// the handler returns 'true' for done, allowing the request, and suppressing the error.
func TestFailOpenHandler_ErrorFailOpen(t *testing.T) {
	m := &mockMetrics{}
	res, err, done := failOpenHandler(time.Now(), fmt.Errorf("storage error"), true, m, 10)
	if !done {
		t.Fatal("should be done")
	}
	if !res.Allowed {
		t.Fatal("fail-open should allow")
	}
	if err != nil {
		t.Fatal("fail-open should not return error")
	}
	if m.allows != 1 {
		t.Error("should record allow metric")
	}
}

// TestFailOpenHandler_ErrorFailClosed ensures that when an error occurs and FailOpen is false,
// the handler returns 'true' for done, denying the request, and returning the error.
func TestFailOpenHandler_ErrorFailClosed(t *testing.T) {
	m := &core.NoopMetrics{}
	res, err, done := failOpenHandler(time.Now(), fmt.Errorf("storage error"), false, m, 10)
	if !done {
		t.Fatal("should be done")
	}
	if res.Allowed {
		t.Fatal("fail-closed should deny")
	}
	if err == nil {
		t.Fatal("fail-closed should return error")
	}
}

func TestDurationHelpers_ClampAndRoundUp(t *testing.T) {
	if got := clampDuration(-time.Second); got != 0 {
		t.Errorf("clampDuration(-1s) = %v, want 0", got)
	}
	cases := []struct {
		in         time.Duration
		wantMillis int64
		wantMicros int64
	}{
		{-time.Second, 0, 0},
		{0, 0, 0},
		{time.Nanosecond, 1, 1}, // positive durations must not collapse to "no TTL"
		{1500 * time.Millisecond, 1500, 1_500_000},
	}
	for _, tc := range cases {
		if got := durationToMilliseconds(tc.in); got != tc.wantMillis {
			t.Errorf("durationToMilliseconds(%v) = %d, want %d", tc.in, got, tc.wantMillis)
		}
		if got := durationToMicros(tc.in); got != tc.wantMicros {
			t.Errorf("durationToMicros(%v) = %d, want %d", tc.in, got, tc.wantMicros)
		}
	}
}

// fakeScriptStore takes the Redis path without a server.
type fakeScriptStore struct {
	failingStore
	values []int64
	err    error
}

func (s *fakeScriptStore) EvalScript(context.Context, string, []string, ...int64) ([]int64, error) {
	return s.values, s.err
}

func TestRedisPath_ScriptFailures(t *testing.T) {
	constructors := map[string]func(core.Config, storage.Storage) core.Limiter{
		"SlidingWindow": NewSlidingWindowLimiter,
		"TokenBucket":   NewTokenBucketLimiter,
		"LeakyBucket":   NewLeakyBucketLimiter,
	}
	stores := map[string]*fakeScriptStore{
		"script error":     {err: fmt.Errorf("redis down")},
		"malformed result": {values: []int64{1, 2}},
	}
	for algo, construct := range constructors {
		for failure, store := range stores {
			for _, failOpen := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/failOpen=%v", algo, failure, failOpen), func(t *testing.T) {
					m := &mockMetrics{}
					limiter := construct(core.Config{Limit: 5, Window: time.Second, FailOpen: failOpen, Metrics: m}, store)

					res, err := limiter.Allow(context.Background(), "k")

					if res.Allowed != failOpen || (err == nil) != failOpen {
						t.Fatalf("got (allowed=%v, err=%v) with failOpen=%v", res.Allowed, err, failOpen)
					}
					if res.Limit != 5 {
						t.Errorf("limit = %d, want 5", res.Limit)
					}
					if failOpen && m.allows != 1 {
						t.Errorf("allow metric = %d, want 1", m.allows)
					}
				})
			}
		}
	}
}

func TestRedisKeyBase(t *testing.T) {
	tests := map[string]string{
		"user-1": "gorl:tb:{user-1}", // must not change: live counters use this name
		"a}b":    "gorl:tb:{a}b}",
		"":       "gorl:tb:_:{_}",
		"}x":     "gorl:tb:_:{_}x}",
	}
	for key, want := range tests {
		if got := redisKeyBase("gorl:tb", key); got != want {
			t.Errorf("redisKeyBase(%q) = %q, want %q", key, got, want)
		}
	}
}
