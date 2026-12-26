package gorl

import (
	"context"
	"errors"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/storage"
)

const (
	denyUntilPrefix = "gorl:deny:until:"
	denyResetPrefix = "gorl:deny:reset:"
)

// denyCache answers from remembered denials before anything else runs. It sits outside
// the fallback layer: a denial served from memory says nothing about the backend's
// health, so it must not reach the circuit breaker.
type denyCache struct {
	next    core.Limiter
	store   storage.Storage // in-memory; its methods never return an error
	limit   int
	metrics core.MetricsCollector
}

func (d *denyCache) Allow(ctx context.Context, key string) (core.Result, error) {
	start := time.Now()
	until, _ := d.store.Get(ctx, denyUntilPrefix+key)
	retryAfter := time.Duration(int64(until) - start.UnixNano())
	if retryAfter <= 0 {
		return d.next.Allow(ctx, key)
	}

	resetAt, _ := d.store.Get(ctx, denyResetPrefix+key)
	reset := time.Duration(int64(resetAt) - start.UnixNano())
	d.metrics.IncDeny()
	d.metrics.ObserveLatency(time.Since(start))
	return core.Result{Limit: d.limit, Reset: max(reset, retryAfter), RetryAfter: retryAfter}, nil
}

func (d *denyCache) Close() error {
	return errors.Join(d.next.Close(), d.store.Close())
}

// denyRecorder wraps the backend limiter and remembers its denials until their
// RetryAfter has passed. The backend would deny those requests anyway, so skipping it
// does not change any decision. Allowed requests are never remembered.
type denyRecorder struct {
	core.Limiter
	store storage.Storage
}

func (d *denyRecorder) Allow(ctx context.Context, key string) (core.Result, error) {
	start := time.Now()
	res, err := d.Limiter.Allow(ctx, key)
	if err != nil || res.Allowed {
		return res, err
	}
	// Counted from before the call, so network time never makes a denial outlive the backend's.
	if ttl := res.RetryAfter - time.Since(start); ttl > 0 {
		_ = d.store.Set(ctx, denyResetPrefix+key, float64(start.Add(res.Reset).UnixNano()), ttl)
		_ = d.store.Set(ctx, denyUntilPrefix+key, float64(start.Add(res.RetryAfter).UnixNano()), ttl)
	}
	return res, nil
}
