package echomw

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
	"github.com/labstack/echo/v4"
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

func TestRateLimit_Allowed(t *testing.T) {
	e := echo.New()
	limiter := &mockLimiter{result: core.Result{
		Allowed: true, Limit: 10, Remaining: 9, Reset: 30 * time.Second,
	}}

	handler := RateLimit(limiter)(func(c echo.Context) error {
		return c.String(http.StatusOK, "ok")
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	if err := handler(c); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("RateLimit-Limit") != "10" {
		t.Errorf("expected RateLimit-Limit=10, got %s", rec.Header().Get("RateLimit-Limit"))
	}
}

func TestRateLimit_Denied(t *testing.T) {
	e := echo.New()
	limiter := &mockLimiter{result: core.Result{
		Allowed: false, Limit: 10, Remaining: 0,
		Reset: 30 * time.Second, RetryAfter: 15 * time.Second,
	}}

	handler := RateLimit(limiter)(func(c echo.Context) error {
		t.Fatal("should not reach handler")
		return nil
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	if err := handler(c); err != nil {
		t.Fatal(err)
	}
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
	e := echo.New()
	var capturedKey string
	limiter := &mockLimiter{result: core.Result{Allowed: true, Limit: 10}}

	handler := RateLimit(limiter, Config{
		KeyFunc: func(c echo.Context) string {
			key := c.Request().Header.Get("X-API-Key")
			capturedKey = key
			return key
		},
	})(func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-API-Key", "test-key-123")
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	handler(c)

	if capturedKey != "test-key-123" {
		t.Errorf("expected key 'test-key-123', got '%s'", capturedKey)
	}
}

func TestRateLimit_OmitsZeroDurationHeaders(t *testing.T) {
	e := echo.New()
	limiter := &mockLimiter{result: core.Result{
		Allowed: false, Limit: 10, Remaining: 0,
	}}

	handler := RateLimit(limiter)(func(c echo.Context) error {
		t.Fatal("should not reach handler")
		return nil
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	if err := handler(c); err != nil {
		t.Fatal(err)
	}

	if rec.Header().Get("RateLimit-Reset") != "" {
		t.Fatalf("expected RateLimit-Reset to be omitted, got %q", rec.Header().Get("RateLimit-Reset"))
	}
	if rec.Header().Get("Retry-After") != "" {
		t.Fatalf("expected Retry-After to be omitted, got %q", rec.Header().Get("Retry-After"))
	}
}

func TestRateLimitByResource_UsesRoutePath(t *testing.T) {
	e := echo.New()
	limiter := &mockResourceLimiter{result: core.Result{Allowed: true, Limit: 10, Remaining: 9}}

	e.GET("/users/:id", func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	}, RateLimitByResource(limiter))

	req := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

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
		e := echo.New()
		limiter := &mockLimiter{err: echo.ErrInternalServerError}
		h := RateLimit(limiter)(func(c echo.Context) error {
			t.Fatal("should not reach handler")
			return nil
		})
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
		if err := h(c); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", rec.Code)
		}
	})

	t.Run("custom error handler", func(t *testing.T) {
		e := echo.New()
		limiter := &mockLimiter{err: echo.ErrInternalServerError}
		called := false
		h := RateLimit(limiter, Config{
			ErrorHandler: func(c echo.Context, err error) error {
				called = true
				return c.String(http.StatusServiceUnavailable, "unavailable")
			},
		})(func(c echo.Context) error { return nil })
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
		if err := h(c); err != nil {
			t.Fatal(err)
		}
		if !called || rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected custom error handler 503, called=%v code=%d", called, rec.Code)
		}
	})

	t.Run("custom denied handler", func(t *testing.T) {
		e := echo.New()
		limiter := &mockLimiter{result: core.Result{Allowed: false, Limit: 5}}
		h := RateLimit(limiter, Config{
			DeniedHandler: func(c echo.Context) error {
				return c.String(http.StatusTooManyRequests, "slow down")
			},
		})(func(c echo.Context) error { return nil })
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
		if err := h(c); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusTooManyRequests || rec.Body.String() != "slow down" {
			t.Fatalf("unexpected response: %d %q", rec.Code, rec.Body.String())
		}
	})
}

func TestRateLimitByResource_DeniedAndErrorPaths(t *testing.T) {
	t.Run("default denied", func(t *testing.T) {
		e := echo.New()
		limiter := &mockResourceLimiter{result: core.Result{Allowed: false, Limit: 5, RetryAfter: 5 * time.Second}}
		h := RateLimitByResource(limiter)(func(c echo.Context) error {
			t.Fatal("should not reach handler")
			return nil
		})
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/fallback", nil), rec)
		if err := h(c); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429, got %d", rec.Code)
		}
		if limiter.resource != "/fallback" {
			t.Fatalf("expected fallback resource /fallback, got %q", limiter.resource)
		}
	})

	t.Run("custom denied handler", func(t *testing.T) {
		e := echo.New()
		limiter := &mockResourceLimiter{result: core.Result{Allowed: false, Limit: 5}}
		h := RateLimitByResource(limiter, Config{
			DeniedHandler: func(c echo.Context) error {
				return c.NoContent(http.StatusTooManyRequests)
			},
		})(func(c echo.Context) error { return nil })
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/r", nil), rec)
		if err := h(c); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429, got %d", rec.Code)
		}
	})

	t.Run("default and custom error handler", func(t *testing.T) {
		e := echo.New()
		limiter := &mockResourceLimiter{err: echo.ErrInternalServerError}
		h := RateLimitByResource(limiter)(func(c echo.Context) error { return nil })
		rec := httptest.NewRecorder()
		c := e.NewContext(httptest.NewRequest(http.MethodGet, "/r", nil), rec)
		if err := h(c); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", rec.Code)
		}

		hCustom := RateLimitByResource(limiter, Config{
			ErrorHandler: func(c echo.Context, err error) error {
				return c.NoContent(http.StatusServiceUnavailable)
			},
		})(func(c echo.Context) error { return nil })
		rec2 := httptest.NewRecorder()
		c2 := e.NewContext(httptest.NewRequest(http.MethodGet, "/r", nil), rec2)
		if err := hCustom(c2); err != nil {
			t.Fatal(err)
		}
		if rec2.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d", rec2.Code)
		}
	})
}
