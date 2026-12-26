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
	if f.breaker.tryAcquire(f.breaker.now()) {
		remoteCtx, cancel := context.WithTimeout(ctx, fallbackTimeout)
		res, err := f.remote.Allow(remoteCtx, key)
		cancel()
		if err == nil {
			f.breaker.recordSuccess()
			return res, nil
		}
		// The caller went away; that says nothing about the backend.
		if errors.Is(ctx.Err(), context.Canceled) {
			return res, err
		}
		f.breaker.recordFailure(f.breaker.now())
	}
	return f.local.Allow(ctx, key)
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

func (b *circuitBreaker) recordFailure(now time.Duration) {
	// retryAt first: once failures reaches the threshold, retryAt must be valid.
	b.retryAt.Store(int64(now + breakerCooldown))
	b.failures.Add(1)
}
