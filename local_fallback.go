package gorl

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/storage"
	"github.com/AliRizaAynaci/gorl/v2/storage/inmem"
)

// shortcut: fixed values, make them configurable when a deployment's healthy backend is slower than this.
const (
	fallbackTimeout  = 100 * time.Millisecond
	breakerThreshold = 5
	breakerCooldown  = time.Second
	// A caller deadline that expires sooner than this is not held against the backend.
	minBackendWait = 20 * time.Millisecond
)

// localState is the in-process state shared by every limiter built on one backend.
type localState struct {
	store   storage.Storage
	breaker *circuitBreaker
}

// newLocalState returns nil when no local layer is enabled.
func newLocalState(localFallback bool) *localState {
	if !localFallback {
		return nil
	}
	return &localState{store: inmem.NewInMemoryStore(), breaker: newCircuitBreaker()}
}

// fallbackLimiter asks the backend first and decides from process-local state
// when the backend fails, is too slow, or is known to be down.
type fallbackLimiter struct {
	remote  core.Limiter
	local   core.Limiter
	breaker *circuitBreaker
}

func (f *fallbackLimiter) Allow(ctx context.Context, key string) (core.Result, error) {
	if start := f.breaker.now(); f.breaker.tryAcquire(start) {
		remoteCtx, cancel := context.WithTimeout(ctx, fallbackTimeout)
		res, err := f.remote.Allow(remoteCtx, key)
		cancel()
		if err == nil {
			f.breaker.recordSuccess()
			return res, nil
		}
		// Callers may control their own deadline (gRPC clients do), so a canceled or
		// very short call must neither open the breaker nor use up its probe.
		now := f.breaker.now()
		if errors.Is(ctx.Err(), context.Canceled) || (deadlinePassed(ctx) && now-start < minBackendWait) {
			f.breaker.releaseProbe(now)
			return res, err
		}
		f.breaker.recordFailure(now)
	}
	return f.local.Allow(ctx, key)
}

// deadlinePassed compares times because a socket timeout can surface just before ctx.Err is set.
func deadlinePassed(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}

func (f *fallbackLimiter) Close() error {
	return errors.Join(f.remote.Close(), f.local.Close())
}

// circuitBreaker opens after breakerThreshold consecutive failures. While open it
// lets one call through per breakerCooldown to check whether the backend is back.
type circuitBreaker struct {
	epoch    time.Time
	failures atomic.Int64
	retryAt  atomic.Int64 // offset from epoch
}

func newCircuitBreaker() *circuitBreaker {
	return &circuitBreaker{epoch: time.Now()}
}

// now is an offset from epoch so that wall clock jumps cannot hold the breaker open.
func (b *circuitBreaker) now() time.Duration {
	return time.Since(b.epoch)
}

func (b *circuitBreaker) tryAcquire(now time.Duration) bool {
	if b.failures.Load() < breakerThreshold {
		return true
	}
	retryAt := b.retryAt.Load()
	return int64(now) >= retryAt && b.retryAt.CompareAndSwap(retryAt, int64(now+breakerCooldown))
}

func (b *circuitBreaker) recordSuccess() {
	if b.failures.Load() != 0 {
		b.failures.Store(0)
	}
}

// releaseProbe lets the next call probe right away. It has no effect while closed.
func (b *circuitBreaker) releaseProbe(now time.Duration) {
	b.retryAt.Store(int64(now))
}

func (b *circuitBreaker) recordFailure(now time.Duration) {
	// retryAt first: once failures reaches the threshold, retryAt must be valid.
	b.retryAt.Store(int64(now + breakerCooldown))
	b.failures.Add(1)
}
