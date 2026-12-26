<p align="center">
  <img src="assets/logo.png" alt="GoRL Logo" width="180"/>
</p>

<p align="center">
  <a href="https://gorl.aynacialiriza.com"><strong>Read the GoRL documentation →</strong></a>
</p>

<p align="center">
  <a href="https://pkg.go.dev/github.com/AliRizaAynaci/gorl/v2"><img src="https://pkg.go.dev/badge/github.com/AliRizaAynaci/gorl/v2.svg" alt="Go Reference"/></a>
  <a href="https://github.com/AliRizaAynaci/gorl/actions/workflows/ci.yml"><img src="https://github.com/AliRizaAynaci/gorl/actions/workflows/ci.yml/badge.svg?branch=main" alt="Go CI"/></a>
  <a href="https://codecov.io/gh/AliRizaAynaci/gorl"><img src="https://codecov.io/gh/AliRizaAynaci/gorl/graph/badge.svg" alt="codecov"/></a>
  <a href="https://github.com/AliRizaAynaci/gorl/releases/latest"><img src="https://img.shields.io/github/v/release/AliRizaAynaci/gorl?style=flat-square" alt="Latest Release"/></a>
  <a href="https://github.com/AliRizaAynaci/gorl/stargazers"><img src="https://img.shields.io/github/stars/AliRizaAynaci/gorl?style=flat-square&amp;logo=github" alt="GitHub stars"/></a>
  <a href="https://github.com/avelino/awesome-go#middlewares"><img src="https://awesome.re/mentioned-badge-flat.svg" alt="Mentioned in Awesome Go"/></a>
  <a href="https://github.com/AliRizaAynaci/gorl/blob/main/LICENSE"><img src="https://img.shields.io/github/license/AliRizaAynaci/gorl?style=flat-square" alt="License"/></a>
</p>

# GoRL - High-Performance Rate Limiter Library

GoRL is a modular, production-minded rate limiter library for Go. Four algorithms, in-memory or atomic Redis Lua state, per-resource policies, Prometheus metrics, and middleware for `net/http`, Gin, Fiber, and Echo behind one small API.

> **At a glance:** Lock-sharded in-memory execution down to **~58 ns/op** (parallel Fixed Window), single round-trip **atomic Redis Lua** scripts for all 4 algorithms, and built-in `FailOpen` / `FailClose` behavior.

---

## Table of Contents

* [Why GoRL?](#why-gorl)
* [Features](#features)
* [Installation](#installation)
* [Quick Start](#quick-start)
* [Resource-Scoped Limits](#resource-scoped-limits)
* [Docs](#docs)
* [Usage Examples](#usage-examples)
* [Observability](#observability)
* [Benchmarks](#benchmarks)
* [Storage Backends](#storage-backends)
* [Custom Storage Backend](#custom-storage-backend)
* [Contributing](#contributing)
* [License](#license)

## Why GoRL?

| Capability | `golang.org/x/time/rate` | `ulule/limiter` | `go-chi/httprate` | **GoRL** |
| --- | --- | --- | --- | --- |
| Algorithms | Token Bucket | Fixed Window | Sliding Window | **Fixed, Sliding, Token, Leaky** |
| Distributed Redis | No (in-memory only) | Yes | Optional plugin | **Yes (atomic Lua for all 4)** |
| Per-resource policies | Manual | Manual | Per-route | **Built-in (`ResourceLimiter` + YAML/JSON)** |
| Fail-open / Fail-close | N/A | Manual error handler | Configurable | **Built-in (`FailOpen`)** |
| HTTP middleware | No | `net/http`, Gin, FastHTTP | `net/http` | **`net/http`, Gin, Fiber, Echo** |
| Metrics abstraction | No | No | Custom hooks | **Built-in `MetricsCollector` + Prometheus** |

## Features

* **Algorithms**: Fixed Window, Sliding Window, Token Bucket, Leaky Bucket
* **Storage**: In-memory, Redis, Redis Cluster (with your own client), or any custom store (via `Storage` interface)
* **Atomic Redis Execution**: Built-in Redis-backed limiters use Lua-scripted state transitions
* **Fail-Open / Fail-Close / Local Fallback**: Configurable policy on backend errors
* **Remembered Denials**: Optional `LocalDenyCache` answers repeated requests from an already denied key without asking Redis
* **Key Extraction**: Built-in strategies (remote IP, trusted-proxy forwarded IP, header, path) or custom
* **Resource-Scoped Policies**: Optional per-resource overrides while keeping a shared store and strategy
* **Metrics Collector**: Optional abstraction for counters and histograms, zero-cost when unused
* **Zero Runtime Infrastructure for In-Memory Mode**: No Redis server required; unused framework adapters are not compiled into your binary
* **Middleware Support**: Built-in middleware for `net/http`, Fiber, Gin, and Echo

## Installation

```bash
go get github.com/AliRizaAynaci/gorl/v2
```

## Quick Start

```go
import (
  "context"
  "fmt"
  "time"

  "github.com/AliRizaAynaci/gorl/v2"
  "github.com/AliRizaAynaci/gorl/v2/core"
)

func main() {
  limiter, err := gorl.New(core.Config{
    Strategy: core.SlidingWindow,
    Limit:    5,
    Window:   1 * time.Minute,
  })
  if err != nil {
    panic(err)
  }
  defer limiter.Close()

  ctx := context.Background()
  for i := 1; i <= 10; i++ {
    res, _ := limiter.Allow(ctx, "user-123")
    fmt.Printf("Request #%d: allowed=%v, remaining=%d\n", i, res.Allowed, res.Remaining)
  }
}
```

## Resource-Scoped Limits

Existing `v2` usage stays exactly the same. If you want per-resource policies,
you can opt into the additive resource-scoped API:

```go
resourceLimiter, err := gorl.NewResourceLimiter(core.ResourceConfig{
  Strategy: core.SlidingWindow,
  DefaultPolicy: core.ResourcePolicy{
    Limit:  100,
    Window: time.Minute,
  },
  Resources: map[string]core.ResourcePolicy{
    "login": {
      Limit:  5,
      Window: time.Minute,
    },
    "search": {
      Limit:  50,
      Window: time.Second,
    },
  },
})
if err != nil {
  panic(err)
}
defer resourceLimiter.Close()

res, err := resourceLimiter.AllowResource(context.Background(), "login", "user-123")
if err != nil {
  panic(err)
}

fmt.Println(res.Allowed, res.Remaining)
```

Unknown resources use the configured `DefaultPolicy`, so named overrides are
optional rather than required.

### Load Resource Config from JSON or YAML

Example `limits.yaml`:

```yaml
gorl:
  strategy: sliding_window
  redis_url: redis://localhost:6379/0
  fail_open: false
  default:
    limit: 100
    window: 1m
  resources:
    login:
      limit: 5
      window: 1m
    search:
      limit: 50
      window: 1s
```

```go
import (
  "github.com/AliRizaAynaci/gorl/v2"
  "github.com/AliRizaAynaci/gorl/v2/config"
)

cfg, err := config.LoadResourceConfig("limits.yaml")
if err != nil {
  panic(err)
}

resourceLimiter, err := gorl.NewResourceLimiter(cfg)
if err != nil {
  panic(err)
}
defer resourceLimiter.Close()
```

## Docs

Guides, examples and reference are on the documentation site:

- **[GoRL Documentation](https://gorl.aynacialiriza.com)**

Recommended entry points:

- [Getting Started](https://gorl.aynacialiriza.com/docs/guides/getting-started)
- [Choose an Algorithm](https://gorl.aynacialiriza.com/docs/concepts/algorithms)
- [Keys and Resources](https://gorl.aynacialiriza.com/docs/concepts/keys-and-resources)
- [System Overview](https://gorl.aynacialiriza.com/docs/architecture/system-overview)
- [Concurrency and Lock Sharding](https://gorl.aynacialiriza.com/docs/architecture/concurrency)
- [Distributed Semantics](https://gorl.aynacialiriza.com/docs/architecture/distributed-semantics)
- [Middleware Guide](https://gorl.aynacialiriza.com/docs/guides/middleware)
- [Redis in Production](https://gorl.aynacialiriza.com/docs/guides/redis-production)
- [Troubleshooting](https://gorl.aynacialiriza.com/docs/guides/troubleshooting)
- [Public API Reference](https://gorl.aynacialiriza.com/docs/reference/public-api)

## Usage Examples

### HTTP Middleware (Built-in)

GoRL ships with a ready-to-use `net/http` middleware under `middleware/http`.

**Basic Usage (handler wrapping):**

```go
import (
  "net/http"

  "github.com/AliRizaAynaci/gorl/v2"
  "github.com/AliRizaAynaci/gorl/v2/core"
  mw "github.com/AliRizaAynaci/gorl/v2/middleware/http"
)

limiter, _ := gorl.New(core.Config{
  Strategy: core.SlidingWindow,
  Limit:    10,
  Window:   1 * time.Minute,
})

mux := http.NewServeMux()
mux.Handle("/api/", mw.RateLimit(limiter, mw.Options{
  KeyFunc: mw.KeyByRemoteAddr(),
}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
  w.Write([]byte("OK"))
})))

http.ListenAndServe(":8080", mux)
```

**Middleware Chaining:**

```go
rl := mw.NewMiddleware(limiter, mw.Options{
  KeyFunc: mw.KeyByHeader("X-API-Key"),
})

mux.Handle("/api/", rl(myHandler))
```

The middleware always sets `RateLimit-Limit` and `RateLimit-Remaining`, and
adds `RateLimit-Reset` and `Retry-After` when the limiter returns a reliable
duration.

**Available Key Extractors:**
- `mw.KeyByRemoteAddr()` — immediate peer IP from `RemoteAddr` (default when `KeyFunc` is omitted; ignores forwarding headers)
- `mw.KeyByForwardedIP(trustedProxies...)` — client IP from `X-Forwarded-For` / `X-Real-Ip` only when the immediate peer matches a trusted proxy IP or CIDR
- `mw.KeyByHeader("X-API-Key")` — any request header
- `mw.KeyByPath()` — IP + request path (per-endpoint limiting)
- `mw.KeyByIP()` — *(deprecated)* legacy extractor that trusts `X-Forwarded-For` and `X-Real-Ip` without proxy validation

### HTTP Middleware (Resource-Scoped)

```go
resourceLimiter, _ := gorl.NewResourceLimiter(core.ResourceConfig{
  Strategy: core.SlidingWindow,
  DefaultPolicy: core.ResourcePolicy{
    Limit:  100,
    Window: time.Minute,
  },
  Resources: map[string]core.ResourcePolicy{
    "/login": {Limit: 5, Window: time.Minute},
    "/search": {Limit: 50, Window: time.Second},
  },
})

mux.Handle("/", mw.RateLimitByResource(resourceLimiter, mw.Options{
  KeyFunc:      mw.KeyByRemoteAddr(),
  ResourceFunc: mw.ResourceByPath(),
}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
  w.Write([]byte("OK"))
})))
```

### Fiber

```go
import (
  "github.com/gofiber/fiber/v2"
  "github.com/AliRizaAynaci/gorl/v2"
  "github.com/AliRizaAynaci/gorl/v2/core"
  fibermw "github.com/AliRizaAynaci/gorl/v2/middleware/fiber"
)

limiter, _ := gorl.New(core.Config{
  Strategy: core.FixedWindow, Limit: 100, Window: time.Minute,
})

app := fiber.New()
app.Use(fibermw.RateLimit(limiter)) // key defaults to c.IP()
app.Listen(":3000")
```

### Gin

```go
import (
  "github.com/gin-gonic/gin"
  "github.com/AliRizaAynaci/gorl/v2"
  "github.com/AliRizaAynaci/gorl/v2/core"
  ginmw "github.com/AliRizaAynaci/gorl/v2/middleware/gin"
)

limiter, _ := gorl.New(core.Config{
  Strategy: core.SlidingWindow, Limit: 100, Window: time.Minute,
})

r := gin.Default()
r.Use(ginmw.RateLimit(limiter)) // key defaults to c.ClientIP()
r.Run(":8080")
```

### Echo

```go
import (
  "github.com/labstack/echo/v4"
  "github.com/AliRizaAynaci/gorl/v2"
  "github.com/AliRizaAynaci/gorl/v2/core"
  echomw "github.com/AliRizaAynaci/gorl/v2/middleware/echo"
)

limiter, _ := gorl.New(core.Config{
  Strategy: core.TokenBucket, Limit: 100, Window: time.Minute,
})

e := echo.New()
e.Use(echomw.RateLimit(limiter)) // key defaults to c.RealIP()
e.Start(":8080")
```

> All framework middlewares set `RateLimit-Limit` and `RateLimit-Remaining`,
> and add duration-based headers when reliable timing data is available.
> Pass a custom `Config{KeyFunc: ..., ResourceFunc: ...}` to override the default
> key or resource extraction behavior.

### Docker & Redis Backend

```bash
docker run --name redis-limiter -p 6379:6379 -d redis
```

```go
limiter, err := gorl.New(core.Config{
  Strategy: core.TokenBucket,
  Limit:    100,
  Window:   1 * time.Minute,
  RedisURL: "redis://localhost:6379/0",
})
if err != nil {
  panic(err)
}
```

## Observability

GoRL provides an optional metrics collector abstraction. Below is an example integrating Prometheus:

```go
import (
  "log"
  "net/http"
  "time"

  "github.com/AliRizaAynaci/gorl/v2"
  "github.com/AliRizaAynaci/gorl/v2/core"
  "github.com/AliRizaAynaci/gorl/v2/metrics"
  mw "github.com/AliRizaAynaci/gorl/v2/middleware/http"
  "github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
  // Create and register Prometheus collector
  pm := metrics.NewPrometheusCollector("gorl", "sliding_window")
  metrics.RegisterPrometheusCollectors(pm)

  // Initialize limiter with metrics enabled
  limiter, err := gorl.New(core.Config{
    Strategy: core.SlidingWindow,
    Limit:    5,
    Window:   1 * time.Minute,
    RedisURL: "redis://localhost:6379/0",
    Metrics:  pm,
  })
  if err != nil {
    log.Fatal(err)
  }
  defer limiter.Close()

  // Expose Prometheus metrics endpoint
  http.Handle("/metrics", promhttp.Handler())

  // Application handler with rate limiting middleware
  http.Handle("/api", mw.RateLimitFunc(limiter, mw.Options{
    KeyFunc: mw.KeyByHeader("X-API-Key"),
  }, func(w http.ResponseWriter, r *http.Request) {
    w.Write([]byte("OK"))
  }))

  log.Println("Listening on :8080")
  log.Fatal(http.ListenAndServe(":8080", nil))
}
```

The collector exports `allow_total`, `deny_total`, `request_duration_seconds` and
`backend_errors_total`. Alert on the last one: with `FailOpen` or `LocalFallback` it is the
only sign that the backend is failing. A custom collector receives the same signal by
implementing `core.ErrorRecorder`.

## Benchmarks

Every figure is the **median of 10 samples** summarized with `benchstat`, measured
on Apple M4 with Go 1.26.0 against the current release. Redis figures used Redis
7.4.12 in a local `redis:7-alpine` container. `±` is the sample spread.

```bash
GORL_REDIS_URL=redis://127.0.0.1:6379/0 \
go test ./internal/algorithms \
  -run=^$ \
  -bench='^Benchmark(Redis_)?(FixedWindow|SlidingWindow|TokenBucket|LeakyBucket)_' \
  -benchmem \
  -benchtime=0.3s \
  -count=10 | tee results.txt

benchstat results.txt
```

### Scenarios

| Scenario | What it measures |
| --- | --- |
| Single key | One key, one goroutine, request allowed. |
| Multi key | 1024 distinct keys, one goroutine, request allowed. |
| Denied | Limit already exhausted, so the rejection path runs. |
| Parallel, single key | Every goroutine competes for the same key. |
| Parallel, multi key | Goroutines spread across 1024 distinct keys. |

### In-Memory Backend

Time per operation (ns/op):

| Algorithm | Single key | Multi key | Denied | Parallel, single key | Parallel, multi key |
| --- | ---: | ---: | ---: | ---: | ---: |
| Fixed Window | 212.0 ± 9% | 220.8 ± 5% | 210.1 ± 3% | 259.3 ± 3% | **57.7 ± 15%** |
| Sliding Window | 550.0 ± 24% | 534.4 ± 15% | 410.0 ± 9% | 542.8 ± 4% | **189.9 ± 21%** |
| Token Bucket | 529.0 ± 41% | 549.5 ± 14% | 480.3 ± 7% | 589.2 ± 4% | **243.0 ± 19%** |
| Leaky Bucket | 539.3 ± 37% | 570.9 ± 16% | 500.9 ± 10% | 605.7 ± 5% | **245.2 ± 21%** |

Allocations are constant per algorithm across every scenario: Fixed Window
4 allocs/op (64–72 B/op), Sliding Window 9 allocs/op (168–192 B/op), Token Bucket
and Leaky Bucket 12 allocs/op (272–288 B/op).

The two parallel columns are the interesting pair. `Parallel, single key`
gains nothing over the sequential case because one key must stay serialized, while
`Parallel, multi key` is the fastest column because unrelated keys hold different
lock shards and run concurrently. See
[Concurrency and lock sharding](https://gorl.aynacialiriza.com/docs/architecture/concurrency)
for how that works and what it changed.

### Redis Backend

Time per operation (µs/op):

| Algorithm | Single key | Multi key | Denied | Parallel, single key | Parallel, multi key |
| --- | ---: | ---: | ---: | ---: | ---: |
| Fixed Window | 168.9 ± 21% | 160.7 ± 2% | 154.7 ± 4% | 60.1 ± 3% | 59.8 ± 4% |
| Sliding Window | 166.0 ± 6% | 166.6 ± 5% | 165.7 ± 7% | 59.5 ± 4% | 58.6 ± 7% |
| Token Bucket | 165.0 ± 4% | 162.5 ± 5% | 163.8 ± 6% | 60.0 ± 4% | 60.0 ± 3% |
| Leaky Bucket | 166.3 ± 7% | 163.3 ± 3% | 163.5 ± 7% | 60.5 ± 4% | 59.3 ± 7% |

Allocations per operation: Fixed Window 16–17 allocs (456–490 B), Sliding Window
26–27 allocs (~1.01–1.08 KiB), Token Bucket 23–24 allocs (896–947 B), Leaky
Bucket 24 allocs (904–954 B).

Redis numbers are dominated by network round-trip time, not by GoRL. That is why
the parallel columns are more than twice as fast: concurrent goroutines overlap
their round trips. Compare Redis figures only against each other on the same host
and network path, never against the in-memory table.

### Latency Percentiles

`BenchmarkLatency_Redis` times every call and compares `LocalDenyCache` off and on.
Sliding Window, in µs, off → on:

| Traffic | p50 | p95 | p99 | Significant? |
| --- | ---: | ---: | ---: | --- |
| Allowed only | 157 → 157 | 176 → 176 | 337 → 422 | no (p = 0.26, 0.70, 0.28) |
| Denied only | 165 → 0.17 | 186 → 0.21 | 352 → 0.25 | yes (p < 0.001) |
| 9 denied per allowed | 159 → 0.29 | 177 → 150 | 329 → 164 | yes (p < 0.001) |
| Normal client, 16 abusive clients | 433 → 153 | 1334 → 173 | 1563 → 397 | yes (p < 0.001) |
| Normal client, 64 abusive clients | 1408 → 155 | 2304 → 180 | 2908 → 644 | yes (p < 0.001) |

![Normal client latency with 64 abusive clients, without and with remembered denials. p50: 1408 and 155 µs, p95: 2304 and 180 µs, p99: 2908 and 644 µs.](assets/latency-under-abuse.svg)

The chart shows the last row. Without abusive traffic, allowed requests do not get faster.

The last two rows measure only the normal client. Each abusive client is over its limit and
sends at most one request per millisecond. The other algorithms show the same pattern. The
cache costs allowed requests one extra allocation (112 B) and no measurable time.

`BenchmarkLatency_InMemory`, in ns, allowed requests. The clock on this machine ticks about
every 42 ns and reading it is part of each figure:

| Algorithm | p50 | p95 | p99 |
| --- | ---: | ---: | ---: |
| Fixed Window | 250 | 292 | 334 |
| Sliding Window | 459 | 541 | 584 |
| Token Bucket | 500 | 542 | 625 |
| Leaky Bucket | 480 | 542 | 625 |

Figures are medians of 10 runs on an Apple M4 laptop with Go 1.26.0 and Redis 7.4.12 in
Docker. p-values are `benchstat`'s Mann-Whitney U test with one run, not one request, as the
sample. With 80 latency comparisons in the full table about four fall below 0.05 by chance,
so treat only p < 0.0006 (0.05 / 80) as a difference. Alternate the order of the two sides so
that machine drift does not favor one, and run allowed traffic by itself. Right after the
abusive clients, Redis still answers slower and the side without the cache looks worse:

```bash
export GORL_REDIS_URL=redis://127.0.0.1:6379/0
for i in $(seq 10); do
  if ((i % 2)); then order="off on"; else order="on off"; fi
  for traffic in allowed 'denied|mixed|bystander'; do
    for cache in $order; do
      go test . -run='^$' -bench="Latency_Redis/algo/traffic=($traffic)/cache=$cache\$" -benchtime=0.3s
    done
  done
done | tee latency.txt

benchstat -col /cache latency.txt
```

These are comparative figures from one machine, not latency guarantees. See
[Benchmarking methodology](https://gorl.aynacialiriza.com/docs/contributing/benchmarking) for the control
group and A/B comparison rules behind any performance claim in this project.

## Storage Backends

GoRL's storage layer uses a minimal key-value interface.

```go
package storage

import (
  "context"
  "time"
)

type Storage interface {
  // Incr atomically increments the value at key by 1, initializing to 1 if missing or expired.
  Incr(ctx context.Context, key string, ttl time.Duration) (float64, error)

  // Get retrieves the numeric value at key, returning 0 if missing or expired.
  Get(ctx context.Context, key string) (float64, error)

  // Set stores the numeric value at key with the specified TTL.
  Set(ctx context.Context, key string, val float64, ttl time.Duration) error

  // Close releases any resources held by the storage backend.
  Close() error
}
```

### In-Memory Store

Lock-free implementation using `sync.Map` and `sync/atomic`:

```go
store := inmem.NewInMemoryStore()
```

* **Use case**: single-instance and unit tests
* **Expiration**: TTL on each write, background GC cleanup
* **Concurrency**: lock-free via atomic CAS operations

### Redis Store

Scalable store leveraging Redis commands:

```go
store, err := redis.NewRedisStore("redis://localhost:6379/0")
```

For production latency budgets, `RedisURL` accepts standard `go-redis` query
parameters such as `dial_timeout`, `read_timeout`, `write_timeout`, and
`pool_size` (for example,
`redis://localhost:6379/0?dial_timeout=500ms&read_timeout=200ms&write_timeout=200ms&max_retries=-1&pool_size=32`).
`max_retries=-1` turns retries off; by default a timed-out call is retried three times,
which multiplies the wait. A deadline on the context passed to `Allow` also bounds the call.
See [Redis in Production](https://gorl.aynacialiriza.com/docs/guides/redis-production) for deployment guidance.

For Redis Cluster, Sentinel, or custom TLS and authentication, pass your own
`go-redis` client:

```go
package main

import (
  "context"
  "fmt"
  "time"

  "github.com/AliRizaAynaci/gorl/v2"
  "github.com/AliRizaAynaci/gorl/v2/core"
  gorlredis "github.com/AliRizaAynaci/gorl/v2/storage/redis"
  "github.com/redis/go-redis/v9"
)

func main() {
  client := redis.NewClusterClient(&redis.ClusterOptions{
    Addrs:                 []string{"redis-1:6379", "redis-2:6379", "redis-3:6379"},
    ContextTimeoutEnabled: true,
  })
  defer client.Close()

  store, err := gorlredis.NewRedisStoreFromClient(client)
  if err != nil {
    panic(err)
  }

  limiter, err := gorl.NewWithStore(core.Config{
    Strategy: core.SlidingWindow,
    Limit:    100,
    Window:   time.Minute,
  }, store)
  if err != nil {
    panic(err)
  }
  defer limiter.Close()

  res, err := limiter.Allow(context.Background(), "user-123")
  if err != nil {
    panic(err)
  }
  fmt.Println("allowed:", res.Allowed, "remaining:", res.Remaining)
}
```

You own that client: closing the limiter leaves it open. Leave `RedisURL` empty.
`NewResourceLimiterWithStore` does the same for resource-scoped limits.

Limiters that share a Redis database and a strategy also share the counter of any key
they have in common. Give each limiter its own keys, for example `api:user-1` and
`login:user-1`, or use one resource-scoped limiter.

Set `ContextTimeoutEnabled: true` in your client's options. Without it `go-redis` ignores
context deadlines while waiting for a reply, and `LocalFallback` cannot cut off a slow Redis.

#### When Redis is slow or down

| Setting | Behavior |
| --- | --- |
| default (fail-close) | `Allow` returns the error |
| `FailOpen: true` | every request is allowed |
| `LocalFallback: true` | each instance keeps limiting from its own memory |

With `LocalFallback`, GoRL waits at most 100ms for Redis. After 5 failures in a row it
stops asking and sends one request per second to check whether Redis is back. While it is
down each instance counts from zero on its own, so together the instances can allow the
configured limit times the number of instances, on top of what Redis already allowed in the
same window. It cannot be combined with `FailOpen`, and Redis must
still be reachable when a limiter is created from `RedisURL`.

#### Taking denied traffic off Redis

`LocalDenyCache: true` remembers a Redis denial in process memory until its `RetryAfter`
has passed and answers repeated requests for that key from there. The limit stays exact,
because Redis would have denied those requests too. Allowed requests always go to Redis, so
this helps with abusive or misbehaving clients, not with traffic that stays under its limit.
See [Latency Percentiles](#latency-percentiles) for measurements.

If you unblock a client by deleting its key in Redis, instances that already denied it keep
doing so until `RetryAfter` has passed.

Combined with `LocalFallback`, remembered denials are checked first. A client that Redis
already denied therefore stays denied during an outage instead of getting a fresh local quota.

Both settings are also available on `ResourceConfig` and in config files as
`local_fallback` and `local_deny_cache`.

* **Execution**: fixed window uses an atomic counter+TTL script; the other built-in algorithms use algorithm-specific Lua scripts
* **TTL Management**: handled inside the Redis script path
* **Use case**: shared state across services
* **Atomicity**: built-in algorithms use Redis Lua scripts for atomic execution

Current distributed guarantees depend on the selected algorithm.

| Backend + Strategy | Multi-instance status |
| --- | --- |
| In-memory + any strategy | single-process only |
| Redis + Fixed Window | supported atomic shared-state path |
| Redis + Sliding Window | supported atomic shared-state path |
| Redis + Token Bucket | supported atomic shared-state path |
| Redis + Leaky Bucket | supported atomic shared-state path |

See [Distributed Semantics](https://gorl.aynacialiriza.com/docs/architecture/distributed-semantics)
for the current support matrix and planned direction.

## Custom Storage Backend

By default, `gorl.New(cfg core.Config)` selects:

* **Redis** (when `cfg.RedisURL` is set)
* **In-memory** (otherwise)

To use another backend (such as JetStream or DynamoDB), implement
[`storage.Storage`](storage/storage.go) (`Incr`, `Get`, `Set`, `Close`) and pass it to
`gorl.NewWithStore` or `gorl.NewResourceLimiterWithStore`. Closing the limiter closes the store.

> **Note:** Built-in algorithms use in-process sharded locks on the generic `storage.Storage` path (`Get`/`Set`/`Incr`). For multi-instance atomic state transitions, see [Distributed Semantics](https://gorl.aynacialiriza.com/docs/architecture/distributed-semantics).

## Key Selection

GoRL accepts a rate-limit key as the second argument to `Allow(ctx, key)`.

- In direct library usage, your application builds and passes that key.
- In middleware usage, the middleware's `KeyFunc` determines the key.

Example:

```go
key := tenantID + ":" + userID
res, err := limiter.Allow(ctx, key)
```

## Resource Selection

Resource-scoped limiters add a second routing dimension on top of keys:

- `resource` selects which policy should be applied
- `key` selects which identity is counted within that policy

Example:

```go
res, err := resourceLimiter.AllowResource(ctx, "github_api", "tenant:acme")
```


## Contributing

1. Fork the repository
2. Create a branch: `git checkout -b feature/YourFeature`
3. Commit changes: `git commit -m "Add feature"`
4. Push to branch: `git push origin feature/YourFeature`
5. Submit a Pull Request

Please review our [CONTRIBUTING.md](CONTRIBUTING.md) for detailed guidelines.

## License

Distributed under the MIT License. See [LICENSE](LICENSE) for details.
