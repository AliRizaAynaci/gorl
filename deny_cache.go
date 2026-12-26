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

// denyCache remembers denials until their RetryAfter has passed. The backend would
// deny those requests anyway, so skipping it does not change any decision.
// Allowed requests always go to the backend.
type denyCache struct {
	next    core.Limiter
	store   storage.Storage // in-memory; its methods never return an error
	limit   int
	metrics core.MetricsCollector
}

func (d *denyCache) Allow(ctx context.Context, key string) (core.Result, error) {
	start := time.Now()
	untilKey := denyUntilPrefix + key
	resetKey := denyResetPrefix + key

	until, _ := d.store.Get(ctx, untilKey)
	if retryAfter := time.Duration(int64(until) - start.UnixNano()); retryAfter > 0 {
		resetAt, _ := d.store.Get(ctx, resetKey)
		reset := time.Duration(int64(resetAt) - start.UnixNano())
		d.metrics.IncDeny()
		d.metrics.ObserveLatency(time.Since(start))
		return core.Result{Limit: d.limit, Reset: max(reset, retryAfter), RetryAfter: retryAfter}, nil
	}

	res, err := d.next.Allow(ctx, key)
	if err != nil || res.Allowed {
		return res, err
	}
	// Counted from before the call, so network time never makes a denial outlive the backend's.
	if ttl := res.RetryAfter - time.Since(start); ttl > 0 {
		_ = d.store.Set(ctx, resetKey, float64(start.Add(res.Reset).UnixNano()), ttl)
		_ = d.store.Set(ctx, untilKey, float64(start.Add(res.RetryAfter).UnixNano()), ttl)
	}
	return res, nil
}

func (d *denyCache) Close() error {
	return errors.Join(d.next.Close(), d.store.Close())
}
