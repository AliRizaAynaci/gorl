package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AliRizaAynaci/gorl/v2/core"
)

// --- Mock Limiter ---

type mockLimiter struct {
	result core.Result
	err    error
	key    string
}

func (m *mockLimiter) Allow(_ context.Context, key string) (core.Result, error) {
	m.key = key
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

// --- Tests ---

func TestRateLimit_Allowed(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{
		Allowed: true, Limit: 10, Remaining: 9,
		Reset: 30 * time.Second,
	}}

	handler := RateLimit(limiter, Options{KeyFunc: KeyByIP()},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("ok"))
		}),
	)

	req := httptest.NewRequest("GET", "/api", nil)
	req.RemoteAddr = "192.168.1.1:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("RateLimit-Limit") != "10" {
		t.Errorf("expected RateLimit-Limit=10, got %s", rec.Header().Get("RateLimit-Limit"))
	}
	if rec.Header().Get("RateLimit-Remaining") != "9" {
		t.Errorf("expected RateLimit-Remaining=9, got %s", rec.Header().Get("RateLimit-Remaining"))
	}
}

func TestRateLimit_Denied(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{
		Allowed: false, Limit: 10, Remaining: 0,
		Reset: 30 * time.Second, RetryAfter: 15 * time.Second,
	}}

	handler := RateLimit(limiter, Options{KeyFunc: KeyByIP()},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("handler should not be called when denied")
		}),
	)

	req := httptest.NewRequest("GET", "/api", nil)
	req.RemoteAddr = "10.0.0.1:9999"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") != "15" {
		t.Errorf("expected Retry-After=15, got %s", rec.Header().Get("Retry-After"))
	}

	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("failed to decode body: %v", err)
	}
	if body["error"] != "rate limit exceeded" {
		t.Errorf("unexpected body: %v", body)
	}
}

func TestRateLimit_LimiterError(t *testing.T) {
	limiter := &mockLimiter{err: core.ErrBackendUnavailable}

	handler := RateLimit(limiter, Options{KeyFunc: KeyByIP()},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("handler should not be called on error")
		}),
	)

	req := httptest.NewRequest("GET", "/api", nil)
	req.RemoteAddr = "10.0.0.1:9999"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
}

func TestRateLimit_CustomDeniedHandler(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{Allowed: false, Limit: 5}}

	customCalled := false
	handler := RateLimit(limiter, Options{
		KeyFunc: KeyByIP(),
		OnDenied: func(w http.ResponseWriter, r *http.Request, res core.Result) {
			customCalled = true
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "1.2.3.4:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !customCalled {
		t.Fatal("custom denied handler was not called")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
}

func TestKeyByIP_XForwardedFor(t *testing.T) {
	kf := KeyByIP()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.50, 70.41.3.18, 150.172.238.178")

	key := kf(req)
	if key != "203.0.113.50" {
		t.Errorf("expected first IP from X-Forwarded-For, got %s", key)
	}
}

func TestKeyByIP_XRealIp(t *testing.T) {
	kf := KeyByIP()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Real-Ip", "10.0.0.42")

	key := kf(req)
	if key != "10.0.0.42" {
		t.Errorf("expected X-Real-Ip value, got %s", key)
	}
}

func TestKeyByIP_RemoteAddr(t *testing.T) {
	kf := KeyByIP()
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "192.168.1.100:54321"

	key := kf(req)
	if key != "192.168.1.100" {
		t.Errorf("expected IP from RemoteAddr, got %s", key)
	}
}

func TestKeyByHeader(t *testing.T) {
	kf := KeyByHeader("X-API-Key")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-API-Key", "my-secret-key")

	key := kf(req)
	if key != "my-secret-key" {
		t.Errorf("expected header value, got %s", key)
	}
}

func TestKeyByPath(t *testing.T) {
	kf := KeyByPath()
	req := httptest.NewRequest("GET", "/api/users", nil)
	req.RemoteAddr = "10.0.0.1:1234"

	key := kf(req)
	if key != "10.0.0.1:/api/users" {
		t.Errorf("expected ip:path key, got %s", key)
	}
}

func TestNewMiddleware_Chaining(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{Allowed: true, Limit: 100, Remaining: 99}}

	rl := NewMiddleware(limiter, Options{KeyFunc: KeyByIP()})
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	})

	handler := rl(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "1.1.1.1:80"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Body.String() != "hello" {
		t.Errorf("expected 'hello', got %s", rec.Body.String())
	}
}

func TestRateLimit_HeadersDisabled(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{Allowed: true, Limit: 10, Remaining: 9}}

	noHeaders := false
	handler := RateLimit(limiter, Options{
		KeyFunc:    KeyByIP(),
		SetHeaders: &noHeaders,
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "1.2.3.4:80"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Header().Get("RateLimit-Limit") != "" {
		t.Error("headers should not be set when disabled")
	}
}

func TestRateLimitByResource_Allowed(t *testing.T) {
	limiter := &mockResourceLimiter{result: core.Result{
		Allowed: true, Limit: 10, Remaining: 9,
		Reset: 30 * time.Second,
	}}

	handler := RateLimitByResource(limiter, Options{KeyFunc: KeyByIP()},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("ok"))
		}),
	)

	req := httptest.NewRequest("GET", "/api/users", nil)
	req.RemoteAddr = "192.168.1.1:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if limiter.resource != "/api/users" {
		t.Fatalf("expected resource /api/users, got %q", limiter.resource)
	}
	if limiter.key != "192.168.1.1" {
		t.Fatalf("expected key 192.168.1.1, got %q", limiter.key)
	}
}

func TestRateLimitByResource_DefaultResourceFuncUsesPath(t *testing.T) {
	limiter := &mockResourceLimiter{result: core.Result{Allowed: true, Limit: 5, Remaining: 4}}

	handler := RateLimitByResource(limiter, Options{
		KeyFunc: KeyByHeader("X-API-Key"),
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/login", nil)
	req.Header.Set("X-API-Key", "key-123")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if limiter.resource != "/login" {
		t.Fatalf("expected resource /login, got %q", limiter.resource)
	}
	if limiter.key != "key-123" {
		t.Fatalf("expected key key-123, got %q", limiter.key)
	}
}

func TestRateLimit_OmitsZeroDurationHeaders(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{
		Allowed: false, Limit: 10, Remaining: 0,
	}}

	handler := RateLimit(limiter, Options{KeyFunc: KeyByIP()},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("handler should not be called when denied")
		}),
	)

	req := httptest.NewRequest("GET", "/api", nil)
	req.RemoteAddr = "10.0.0.1:9999"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Header().Get("RateLimit-Reset") != "" {
		t.Fatalf("expected RateLimit-Reset to be omitted, got %q", rec.Header().Get("RateLimit-Reset"))
	}
	if rec.Header().Get("Retry-After") != "" {
		t.Fatalf("expected Retry-After to be omitted, got %q", rec.Header().Get("Retry-After"))
	}
}

func TestRateLimit_DefaultKeyFuncUsesRemoteAddr(t *testing.T) {
	limiter := &mockLimiter{result: core.Result{Allowed: true, Limit: 10, Remaining: 9}}

	handler := RateLimit(limiter, Options{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/api", nil)
	req.RemoteAddr = "198.51.100.10:54321"
	req.Header.Set("X-Forwarded-For", "203.0.113.99")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if limiter.key != "198.51.100.10" {
		t.Fatalf("expected default KeyFunc to use RemoteAddr 198.51.100.10, got %q", limiter.key)
	}
}

func TestKeyByRemoteAddr_IgnoresForwardingHeaders(t *testing.T) {
	kf := KeyByRemoteAddr()
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "[::ffff:192.0.2.25]:8080"
	req.Header.Set("X-Forwarded-For", "203.0.113.1")
	req.Header.Set("X-Real-Ip", "203.0.113.2")

	if got := kf(req); got != "192.0.2.25" {
		t.Fatalf("expected 192.0.2.25, got %q", got)
	}
}

func TestKeyByForwardedIP_ValidationErrors(t *testing.T) {
	cases := [][]string{
		{""},
		{"not-an-ip"},
		{"10.0.0.0/99"},
	}

	for _, tc := range cases {
		_, err := KeyByForwardedIP(tc...)
		if !errors.Is(err, core.ErrConfigInvalid) {
			t.Fatalf("expected ErrConfigInvalid for %v, got %v", tc, err)
		}
	}
}

func TestKeyByForwardedIP_UntrustedPeerIgnoresHeaders(t *testing.T) {
	kf, err := KeyByForwardedIP("10.0.0.0/8", "127.0.0.1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "198.51.100.77:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.1")
	req.Header.Set("X-Real-Ip", "203.0.113.2")

	if got := kf(req); got != "198.51.100.77" {
		t.Fatalf("expected untrusted peer IP 198.51.100.77, got %q", got)
	}
}

func TestKeyByForwardedIP_TrustedChainRightToLeft(t *testing.T) {
	kf, err := KeyByForwardedIP("10.0.0.0/8", "172.16.0.5")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Client 198.51.100.42 sends spoofed "1.2.3.4" to edge proxy 172.16.0.5,
	// which forwards through internal proxy 10.0.0.2.
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.2:443"
	req.Header.Add("X-Forwarded-For", "1.2.3.4")
	req.Header.Add("X-Forwarded-For", "198.51.100.42, 172.16.0.5")

	if got := kf(req); got != "198.51.100.42" {
		t.Fatalf("expected rightmost untrusted client IP 198.51.100.42, got %q", got)
	}
}

func TestKeyByForwardedIP_AllTrustedReturnsLeftmost(t *testing.T) {
	kf, err := KeyByForwardedIP("10.0.0.0/8")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.3:8080"
	req.Header.Set("X-Forwarded-For", "10.0.0.1, 10.0.0.2")

	if got := kf(req); got != "10.0.0.1" {
		t.Fatalf("expected leftmost trusted IP 10.0.0.1, got %q", got)
	}
}

func TestKeyByForwardedIP_MalformedXFFFallsBackToPeer(t *testing.T) {
	kf, err := KeyByForwardedIP("10.0.0.0/8")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.2:8080"
	req.Header.Set("X-Forwarded-For", "198.51.100.42, invalid-ip")

	if got := kf(req); got != "10.0.0.2" {
		t.Fatalf("expected fallback to peer IP 10.0.0.2 on malformed XFF, got %q", got)
	}
}

func TestKeyByForwardedIP_XRealIPFallback(t *testing.T) {
	kf, err := KeyByForwardedIP("127.0.0.1", "2001:db8::/32")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "[2001:db8::1]:8080"
	req.Header.Set("X-Real-Ip", "2001:db9::42")

	if got := kf(req); got != "2001:db9::42" {
		t.Fatalf("expected X-Real-Ip 2001:db9::42, got %q", got)
	}

	reqInvalid := httptest.NewRequest("GET", "/", nil)
	reqInvalid.RemoteAddr = "127.0.0.1:8080"
	reqInvalid.Header.Set("X-Real-Ip", "not-an-ip")

	if got := kf(reqInvalid); got != "127.0.0.1" {
		t.Fatalf("expected peer fallback 127.0.0.1 for invalid X-Real-Ip, got %q", got)
	}
}
