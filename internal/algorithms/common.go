package algorithms

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/storage"
)

type redisScriptRunner interface {
	EvalScript(ctx context.Context, name string, keys []string, args ...int64) ([]int64, error)
}

// resolveScriptRunner reports whether the store executes decisions as atomic
// Redis scripts. Limiters resolve this once at construction so the choice
// between the Redis and generic paths is made in exactly one place.
func resolveScriptRunner(store storage.Storage) redisScriptRunner {
	runner, ok := store.(redisScriptRunner)
	if !ok {
		return nil
	}
	return runner
}

const (
	redisScriptSlidingWindow = "sliding_window"
	redisScriptTokenBucket   = "token_bucket"
	redisScriptLeakyBucket   = "leaky_bucket"
)

// redisKeyBase returns the shared part of a key's Redis names. The {hash tag} puts
// all of them in one Redis Cluster slot, which multi-key scripts require. Redis
// ignores an empty tag, so keys that would produce "{}" get a "_" inside the tag
// and a separate namespace, which keeps them distinct from every other key.
func redisKeyBase(prefix, key string) string {
	if key == "" || key[0] == '}' {
		return prefix + ":_:{_" + key + "}"
	}
	return prefix + ":{" + key + "}"
}

func clampDuration(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	return d
}

func durationToMilliseconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	ms := d / time.Millisecond
	if ms <= 0 {
		return 1
	}
	return int64(ms)
}

func durationToMicros(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	us := d / time.Microsecond
	if us <= 0 {
		return 1
	}
	return int64(us)
}

func microsToDuration(us int64) time.Duration {
	if us <= 0 {
		return 0
	}
	return time.Duration(us) * time.Microsecond
}

func buildRedisScriptResult(limit int, values []int64) (core.Result, error) {
	if len(values) != 4 {
		return core.Result{}, fmt.Errorf("unexpected redis script result length: %d", len(values))
	}
	return core.Result{
		Allowed:    values[0] == 1,
		Limit:      limit,
		Remaining:  int(values[1]),
		Reset:      microsToDuration(values[2]),
		RetryAfter: microsToDuration(values[3]),
	}, nil
}

// failOpenHandler centralizes fail-open logic.
//   - start: timestamp when Allow began (for latency metrics)
//   - err: storage/algorithm error
//   - failOpen: cfg.FailOpen flag
//   - m: metrics collector
//
// Returns (result, done):
//   - done=true: caller should return immediately with (result, retErr)
//   - done=false: no error, continue normal flow
func failOpenHandler(start time.Time, err error, failOpen bool, m core.MetricsCollector, limit int) (core.Result, error, bool) {
	if err == nil {
		return core.Result{}, nil, false
	}
	// A canceled request is the caller leaving, not a backend error.
	if recorder, ok := m.(core.ErrorRecorder); ok && !errors.Is(err, context.Canceled) {
		recorder.IncError()
	}
	if failOpen {
		m.ObserveLatency(time.Since(start))
		m.IncAllow()
		return core.Result{Allowed: true, Limit: limit}, nil, true
	}
	return core.Result{Allowed: false, Limit: limit}, err, true
}
