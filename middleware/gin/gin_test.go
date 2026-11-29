package ginmw

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/gin-gonic/gin"
)

type mockLimiter struct {
	result core.Result
	err    error
}

func (m *mockLimiter) Allow(_ context.Context, _ string) (core.Result, error) {
	return m.result, m.err
}
func (m *mockLimiter) Close() error { return nil }

type mockResourceLimiter struct {
	result   core.Result
	err      error
	resource string
	key      string
}

func (m *mockResourceLimiter) AllowResource(_ context.Context, resource, key string) (core.Result, error) {
	m.resource = resource
	m.key = key
	return m.result, m.err
}
func (m *mockResourceLimiter) Close() error { return nil }

func init() {
	gin.SetMode(gin.TestMode)
}

func TestRateLimit_Allowed(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{
		Allowed: true, Limit: 10, Remaining: 9, Reset: 30 * time.Second,
	}}
	r := gin.New()
	r.Use(RateLimit(limiter))
	r.GET("/", func(c *gin.Context) { c.String(200, "ok") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("RateLimit-Limit") != "10" {
		t.Errorf("expected RateLimit-Limit=10, got %s", rec.Header().Get("RateLimit-Limit"))
	}
}

func TestRateLimit_Denied(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{
		Allowed: false, Limit: 10, Remaining: 0,
		Reset: 30 * time.Second, RetryAfter: 15 * time.Second,
	}}
	r := gin.New()
	r.Use(RateLimit(limiter))
	r.GET("/", func(c *gin.Context) { t.Fatal("should not reach handler") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") != "15" {
		t.Errorf("expected Retry-After=15, got %s", rec.Header().Get("Retry-After"))
	}

	var body map[string]string
	json.NewDecoder(rec.Body).Decode(&body)
	if body["error"] != "rate limit exceeded" {
		t.Errorf("unexpected body: %v", body)
	}
}

func TestRateLimit_CustomKeyFunc(t *testing.T) {
	var capturedKey string
	limiter := &mockLimiter{result: core.Result{Allowed: true, Limit: 10}}
	r := gin.New()
	r.Use(RateLimit(limiter, Config{
		KeyFunc: func(c *gin.Context) string {
			key := c.GetHeader("X-API-Key")
			capturedKey = key
			return key
		},
	}))
	r.GET("/", func(c *gin.Context) { c.Status(200) })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", "test-key-123")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if capturedKey != "test-key-123" {
		t.Errorf("expected key 'test-key-123', got '%s'", capturedKey)
	}
}

func TestRateLimit_OmitsZeroDurationHeaders(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{
		Allowed: false, Limit: 10, Remaining: 0,
	}}
	r := gin.New()
	r.Use(RateLimit(limiter))
	r.GET("/", func(c *gin.Context) { t.Fatal("should not reach handler") })

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Header().Get("RateLimit-Reset") != "" {
		t.Fatalf("expected RateLimit-Reset to be omitted, got %q", rec.Header().Get("RateLimit-Reset"))
	}
	if rec.Header().Get("Retry-After") != "" {
		t.Fatalf("expected Retry-After to be omitted, got %q", rec.Header().Get("Retry-After"))
	}
}

func TestRateLimitByResource_UsesRoutePattern(t *testing.T) {
	limiter := &mockResourceLimiter{result: core.Result{Allowed: true, Limit: 10, Remaining: 9}}
	r := gin.New()
	r.Use(RateLimitByResource(limiter))
	r.GET("/users/:id", func(c *gin.Context) { c.Status(200) })

	req := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if limiter.resource != "/users/:id" {
		t.Fatalf("expected resource /users/:id, got %q", limiter.resource)
	}
	if limiter.key != "10.0.0.1" {
		t.Fatalf("expected key 10.0.0.1, got %q", limiter.key)
	}
}

func TestRateLimit_ErrorsAndCustomHandlers(t *testing.T) {
	t.Run("default error handler returns 500", func(t *testing.T) {
		limiter := &mockLimiter{err: errors.New("backend down")}
		r := gin.New()
		r.Use(RateLimit(limiter))
		r.GET("/", func(c *gin.Context) { t.Fatal("should not reach handler") })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", rec.Code)
		}
	})

	t.Run("custom error handler", func(t *testing.T) {
		limiter := &mockLimiter{err: errors.New("backend down")}
		r := gin.New()
		r.Use(RateLimit(limiter, Config{
			ErrorHandler: func(c *gin.Context, err error) {
				c.String(http.StatusServiceUnavailable, "unavailable")
			},
		}))
		r.GET("/", func(c *gin.Context) { t.Fatal("should not reach handler") })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d", rec.Code)
		}
	})

	t.Run("custom denied handler", func(t *testing.T) {
		limiter := &mockLimiter{result: core.Result{Allowed: false, Limit: 5}}
		r := gin.New()
		r.Use(RateLimit(limiter, Config{
			DeniedHandler: func(c *gin.Context) {
				c.String(http.StatusTooManyRequests, "slow down")
			},
		}))
		r.GET("/", func(c *gin.Context) { t.Fatal("should not reach handler") })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusTooManyRequests || rec.Body.String() != "slow down" {
			t.Fatalf("unexpected response: %d %q", rec.Code, rec.Body.String())
		}
	})
}

func TestRateLimitByResource_DeniedAndErrorPaths(t *testing.T) {
	t.Run("unmatched route falls back to URL path and default denied", func(t *testing.T) {
		limiter := &mockResourceLimiter{result: core.Result{Allowed: false, Limit: 5, RetryAfter: 5 * time.Second}}
		r := gin.New()
		r.Use(RateLimitByResource(limiter))

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/unmatched", nil))
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429, got %d", rec.Code)
		}
		if limiter.resource != "/unmatched" {
			t.Fatalf("expected fallback resource /unmatched, got %q", limiter.resource)
		}
	})

	t.Run("custom denied handler", func(t *testing.T) {
		limiter := &mockResourceLimiter{result: core.Result{Allowed: false, Limit: 5}}
		r := gin.New()
		r.Use(RateLimitByResource(limiter, Config{
			DeniedHandler: func(c *gin.Context) {
				c.Status(http.StatusTooManyRequests)
			},
		}))
		r.GET("/r", func(c *gin.Context) { t.Fatal("should not reach handler") })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/r", nil))
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429, got %d", rec.Code)
		}
	})

	t.Run("default and custom error handler", func(t *testing.T) {
		limiter := &mockResourceLimiter{err: errors.New("backend down")}
		r := gin.New()
		r.Use(RateLimitByResource(limiter))
		r.GET("/r", func(c *gin.Context) { t.Fatal("should not reach handler") })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/r", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", rec.Code)
		}

		r2 := gin.New()
		r2.Use(RateLimitByResource(limiter, Config{
			ErrorHandler: func(c *gin.Context, err error) {
				c.Status(http.StatusServiceUnavailable)
			},
		}))
		r2.GET("/r", func(c *gin.Context) { t.Fatal("should not reach handler") })

		rec2 := httptest.NewRecorder()
		r2.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/r", nil))
		if rec2.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d", rec2.Code)
		}
	})
}
