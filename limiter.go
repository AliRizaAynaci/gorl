// Package gorl is the main package for the rate limiter library.
// It provides a simple entry point (New function) to create rate limiters
// with various algorithms and storage backends.
package gorl

import (
	"fmt"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/AliRizaAynaci/gorl/v2/internal/algorithms"
	"github.com/AliRizaAynaci/gorl/v2/storage"
	"github.com/AliRizaAynaci/gorl/v2/storage/inmem"
	"github.com/AliRizaAynaci/gorl/v2/storage/redis"
)

type limiterConstructor = func(core.Config, storage.Storage) core.Limiter

var strategyRegistry = map[core.StrategyType]limiterConstructor{
	core.FixedWindow:   algorithms.NewFixedWindowLimiter,
	core.TokenBucket:   algorithms.NewTokenBucketLimiter,
	core.SlidingWindow: algorithms.NewSlidingWindowLimiter,
	core.LeakyBucket:   algorithms.NewLeakyBucketLimiter,
}

// New creates a new rate limiter instance using the specified algorithm and storage backend.
// If cfg.RedisURL is provided, Redis is used as the storage backend. Otherwise, an in-memory backend is used.
// Supported strategies: FixedWindow, TokenBucket, SlidingWindow, LeakyBucket.
func New(cfg core.Config) (core.Limiter, error) {
	constructor, err := resolveConstructor(cfg.Strategy, cfg.Validate())
	if err != nil {
		return nil, err
	}

	store, err := newStore(cfg.RedisURL)
	if err != nil {
		return nil, err
	}
	if cfg.RedisURL == "" {
		cfg.LocalFallback, cfg.LocalDenyCache = false, false // the backend is already local
	}

	return newLimiter(cfg, store, constructor), nil
}

// NewWithStore creates a rate limiter on top of an existing storage backend, such as
// one returned by redis.NewRedisStoreFromClient or a custom storage.Storage.
// cfg.RedisURL must be empty. Closing the limiter closes the store.
func NewWithStore(cfg core.Config, store storage.Storage) (core.Limiter, error) {
	constructor, err := resolveConstructor(cfg.Strategy, cfg.Validate())
	if err != nil {
		return nil, err
	}
	if err := validateProvidedStore(cfg.RedisURL, store); err != nil {
		return nil, err
	}
	return newLimiter(cfg, store, constructor), nil
}

// NewResourceLimiter creates a resource-scoped limiter that shares a single storage backend
// while allowing per-resource policies under the same strategy.
func NewResourceLimiter(cfg core.ResourceConfig) (core.ResourceLimiter, error) {
	constructor, err := resolveConstructor(cfg.Strategy, cfg.Validate())
	if err != nil {
		return nil, err
	}

	store, err := newStore(cfg.RedisURL)
	if err != nil {
		return nil, err
	}
	if cfg.RedisURL == "" {
		cfg.LocalFallback, cfg.LocalDenyCache = false, false // the backend is already local
	}

	cfg.Metrics = normalizeMetrics(cfg.Metrics)
	return newResourceRouter(cfg, store, constructor), nil
}

// NewResourceLimiterWithStore is NewResourceLimiter on top of an existing storage backend.
// cfg.RedisURL must be empty. Closing the limiter closes the store.
func NewResourceLimiterWithStore(cfg core.ResourceConfig, store storage.Storage) (core.ResourceLimiter, error) {
	constructor, err := resolveConstructor(cfg.Strategy, cfg.Validate())
	if err != nil {
		return nil, err
	}
	if err := validateProvidedStore(cfg.RedisURL, store); err != nil {
		return nil, err
	}

	cfg.Metrics = normalizeMetrics(cfg.Metrics)
	return newResourceRouter(cfg, store, constructor), nil
}

func newLimiter(cfg core.Config, store storage.Storage, constructor limiterConstructor) core.Limiter {
	cfg.Metrics = normalizeMetrics(cfg.Metrics)
	return buildLimiter(cfg, store, newLocalState(cfg.LocalFallback || cfg.LocalDenyCache), constructor)
}

// buildLimiter creates the algorithm on store and adds the enabled local layers.
// A request passes them in this order: remembered denials, circuit breaker, backend.
func buildLimiter(cfg core.Config, store storage.Storage, local *localState, constructor limiterConstructor) core.Limiter {
	limiter := constructor(cfg, store)
	if cfg.LocalDenyCache {
		limiter = &denyRecorder{Limiter: limiter, store: local.store}
	}
	if cfg.LocalFallback {
		limiter = &fallbackLimiter{
			remote:  limiter,
			local:   constructor(cfg, local.store),
			breaker: local.breaker,
		}
	}
	if cfg.LocalDenyCache {
		limiter = &denyCache{next: limiter, store: local.store, limit: cfg.Limit, metrics: cfg.Metrics}
	}
	return limiter
}

func resolveConstructor(strategy core.StrategyType, validationErr error) (limiterConstructor, error) {
	if validationErr != nil {
		return nil, validationErr
	}
	constructor, ok := strategyRegistry[strategy]
	if !ok {
		return nil, core.ErrUnknownStrategy
	}
	return constructor, nil
}

func validateProvidedStore(redisURL string, store storage.Storage) error {
	if store == nil {
		return fmt.Errorf("%w: store must not be nil", core.ErrConfigInvalid)
	}
	if redisURL != "" {
		return fmt.Errorf("%w: RedisURL must be empty when a store is provided", core.ErrConfigInvalid)
	}
	return nil
}

func normalizeMetrics(metrics core.MetricsCollector) core.MetricsCollector {
	if metrics == nil {
		return &core.NoopMetrics{}
	}
	return metrics
}

func newStore(redisURL string) (storage.Storage, error) {
	if redisURL != "" {
		return redis.NewRedisStore(redisURL)
	}
	return inmem.NewInMemoryStore(), nil
}
