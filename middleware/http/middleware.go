// Package middleware provides HTTP middleware for integrating GoRL rate limiting
// into standard net/http applications.
//
// Usage:
//
//	limiter, _ := gorl.New(core.Config{...})
//	mux := http.NewServeMux()
//	mux.Handle("/api/", middleware.RateLimit(limiter, middleware.Options{
//	    KeyFunc: middleware.KeyByRemoteAddr(),
//	}, myHandler))
//	http.ListenAndServe(":8080", mux)
package middleware

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/AliRizaAynaci/gorl/v2/core"
)

// KeyFunc extracts a rate-limiting key from an HTTP request.
type KeyFunc func(r *http.Request) string

// ResourceFunc extracts the resource identifier from an HTTP request.
type ResourceFunc func(r *http.Request) string

// DeniedHandler is called when a request is rate-limited.
// If nil, a default 429 response is sent.
type DeniedHandler func(w http.ResponseWriter, r *http.Request, result core.Result)

// ErrorHandler is called when the limiter returns an error.
// If nil, a default 500 response is sent.
type ErrorHandler func(w http.ResponseWriter, r *http.Request, err error)

// Options configures the rate-limiting middleware behavior.
type Options struct {
	// KeyFunc extracts the rate-limiting key from the request.
	// Defaults to KeyByRemoteAddr if nil.
	KeyFunc KeyFunc

	// OnDenied is called when a request exceeds the rate limit.
	// If nil, a default JSON 429 response is returned.
	OnDenied DeniedHandler

	// OnError is called when the limiter encounters an internal error.
	// If nil, a default 500 response is returned.
	OnError ErrorHandler

	// ResourceFunc extracts the resource identifier from the request.
	// Used by RateLimitByResource. Defaults to ResourceByPath if nil.
	ResourceFunc ResourceFunc

	// SetHeaders controls whether standard rate-limit headers are added to every response.
	// Defaults to true.
	SetHeaders *bool
}

// shouldSetHeaders returns whether rate-limit headers should be added.
func (o Options) shouldSetHeaders() bool {
	if o.SetHeaders == nil {
		return true
	}
	return *o.SetHeaders
}

// --- Built-in Key Extractors ---

// KeyByRemoteAddr returns a KeyFunc that extracts the immediate peer IP address
// from r.RemoteAddr, ignoring X-Forwarded-For and X-Real-Ip headers.
//
// This is the safest default when the application receives connections directly
// from clients or when proxy trust is not configured.
func KeyByRemoteAddr() KeyFunc {
	return func(r *http.Request) string {
		host := remoteAddrHost(r.RemoteAddr)
		if addr, err := netip.ParseAddr(host); err == nil {
			return addr.Unmap().String()
		}
		return host
	}
}

// KeyByForwardedIP returns a KeyFunc that extracts the client IP from
// X-Forwarded-For or X-Real-Ip only when the immediate peer (r.RemoteAddr)
// matches one of the configured trustedProxies (IP addresses or CIDR prefixes).
//
// When the peer is trusted and X-Forwarded-For is present, the header chain is
// scanned from right to left and the first valid, non-trusted IP is returned.
// If the peer is not trusted, or if forwarding headers are absent or malformed,
// it falls back to the immediate peer IP from r.RemoteAddr.
func KeyByForwardedIP(trustedProxies ...string) (KeyFunc, error) {
	prefixes, err := parseTrustedProxies(trustedProxies)
	if err != nil {
		return nil, err
	}

	return func(r *http.Request) string {
		peerHost := remoteAddrHost(r.RemoteAddr)
		peerAddr, err := netip.ParseAddr(peerHost)
		if err != nil {
			return peerHost
		}
		peerAddr = peerAddr.Unmap()
		peerCanonical := peerAddr.String()

		if !isTrustedProxy(peerAddr, prefixes) {
			return peerCanonical
		}

		if xffValues := r.Header.Values("X-Forwarded-For"); len(xffValues) > 0 {
			var leftmostValid netip.Addr
			hasToken := false

			for i := len(xffValues) - 1; i >= 0; i-- {
				parts := strings.Split(xffValues[i], ",")
				for j := len(parts) - 1; j >= 0; j-- {
					token := strings.TrimSpace(parts[j])
					addr, err := netip.ParseAddr(token)
					if err != nil {
						return peerCanonical
					}
					addr = addr.Unmap()
					hasToken = true
					leftmostValid = addr
					if !isTrustedProxy(addr, prefixes) {
						return addr.String()
					}
				}
			}

			if hasToken {
				return leftmostValid.String()
			}
		}

		if xri := strings.TrimSpace(r.Header.Get("X-Real-Ip")); xri != "" {
			if addr, err := netip.ParseAddr(xri); err == nil {
				return addr.Unmap().String()
			}
			return peerCanonical
		}

		return peerCanonical
	}, nil
}

// KeyByIP returns a KeyFunc that extracts the client IP address.
// It checks X-Forwarded-For and X-Real-Ip headers before falling back to RemoteAddr.
//
// Warning: KeyByIP trusts forwarding headers unconditionally without verifying
// whether the immediate peer is a trusted proxy. Clients can spoof these headers
// unless an upstream reverse proxy strips or overwrites them.
//
// Deprecated: Use KeyByRemoteAddr for direct client connections or
// KeyByForwardedIP when running behind trusted reverse proxies.
func KeyByIP() KeyFunc {
	return func(r *http.Request) string {
		// Check X-Forwarded-For first (proxied requests)
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			// Take the first (client) IP
			if idx := strings.IndexByte(xff, ','); idx != -1 {
				return strings.TrimSpace(xff[:idx])
			}
			return strings.TrimSpace(xff)
		}

		// Check X-Real-Ip
		if xri := r.Header.Get("X-Real-Ip"); xri != "" {
			return xri
		}

		// Fall back to RemoteAddr (strip port)
		return remoteAddrHost(r.RemoteAddr)
	}
}

// KeyByHeader returns a KeyFunc that extracts the key from a specific request header.
// Useful for API key or token-based rate limiting.
func KeyByHeader(header string) KeyFunc {
	return func(r *http.Request) string {
		return r.Header.Get(header)
	}
}

// KeyByPath returns a KeyFunc that combines client IP with the request path,
// enabling per-endpoint rate limiting.
//
// Note: KeyByPath uses KeyByIP for backward compatibility. For proxy-aware
// per-endpoint rate limiting, prefer RateLimitByResource with KeyByRemoteAddr
// or KeyByForwardedIP.
func KeyByPath() KeyFunc {
	ipFunc := KeyByIP()
	return func(r *http.Request) string {
		return ipFunc(r) + ":" + r.URL.Path
	}
}

// ResourceByPath returns a ResourceFunc that uses the request path as the resource identifier.
func ResourceByPath() ResourceFunc {
	return func(r *http.Request) string {
		return r.URL.Path
	}
}

// --- Middleware ---

// RateLimit returns an http.Handler middleware that applies rate limiting.
//
// For every incoming request, it extracts a key using opts.KeyFunc (defaulting
// to KeyByRemoteAddr if nil), calls limiter.Allow, and either passes the request
// to the next handler or returns a 429 Too Many Requests response.
//
// Standard rate-limit headers (RateLimit-Limit, RateLimit-Remaining,
// RateLimit-Reset, Retry-After) are set on all responses by default.
func RateLimit(limiter core.Limiter, opts Options, next http.Handler) http.Handler {
	keyFunc := opts.keyFunc()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := keyFunc(r)

		res, err := limiter.Allow(r.Context(), key)
		if err != nil {
			if opts.OnError != nil {
				opts.OnError(w, r, err)
				return
			}
			http.Error(w, `{"error":"internal server error"}`, http.StatusInternalServerError)
			return
		}

		// Set rate-limit headers on all responses (allowed or denied)
		if opts.shouldSetHeaders() {
			setRateLimitHeaders(w, res)
		}

		if !res.Allowed {
			if opts.OnDenied != nil {
				opts.OnDenied(w, r, res)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, `{"error":"rate limit exceeded","retry_after":"%.0fs"}`, res.RetryAfter.Seconds())
			return
		}

		next.ServeHTTP(w, r)
	})
}

// RateLimitByResource returns an http.Handler middleware that applies resource-scoped rate limiting.
//
// For every incoming request, it extracts both a resource using opts.ResourceFunc
// and a key using opts.KeyFunc (defaulting to KeyByRemoteAddr if nil), calls
// limiter.AllowResource, and either passes the request to the next handler or
// returns a 429 Too Many Requests response.
func RateLimitByResource(limiter core.ResourceLimiter, opts Options, next http.Handler) http.Handler {
	keyFunc := opts.keyFunc()
	resourceFunc := opts.resourceFunc()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := keyFunc(r)
		resource := resourceFunc(r)

		res, err := limiter.AllowResource(r.Context(), resource, key)
		if err != nil {
			if opts.OnError != nil {
				opts.OnError(w, r, err)
				return
			}
			http.Error(w, `{"error":"internal server error"}`, http.StatusInternalServerError)
			return
		}

		if opts.shouldSetHeaders() {
			setRateLimitHeaders(w, res)
		}

		if !res.Allowed {
			if opts.OnDenied != nil {
				opts.OnDenied(w, r, res)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, `{"error":"rate limit exceeded","retry_after":"%.0fs"}`, res.RetryAfter.Seconds())
			return
		}

		next.ServeHTTP(w, r)
	})
}

// RateLimitFunc is a convenience wrapper that accepts an http.HandlerFunc instead of http.Handler.
func RateLimitFunc(limiter core.Limiter, opts Options, next http.HandlerFunc) http.Handler {
	return RateLimit(limiter, opts, next)
}

// RateLimitFuncByResource is a convenience wrapper that accepts an http.HandlerFunc
// instead of http.Handler for resource-scoped limiting.
func RateLimitFuncByResource(limiter core.ResourceLimiter, opts Options, next http.HandlerFunc) http.Handler {
	return RateLimitByResource(limiter, opts, next)
}

// NewMiddleware returns a function that can be used to wrap handlers,
// useful for chaining middleware in frameworks.
//
//	rl := middleware.NewMiddleware(limiter, opts)
//	http.Handle("/api", rl(myHandler))
func NewMiddleware(limiter core.Limiter, opts Options) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return RateLimit(limiter, opts, next)
	}
}

// NewResourceMiddleware returns a function that can be used to wrap handlers
// with resource-scoped rate limiting.
func NewResourceMiddleware(limiter core.ResourceLimiter, opts Options) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return RateLimitByResource(limiter, opts, next)
	}
}

// --- Helpers ---

// setRateLimitHeaders writes standard rate-limit headers to the response.
func setRateLimitHeaders(w http.ResponseWriter, res core.Result) {
	w.Header().Set("RateLimit-Limit", fmt.Sprintf("%d", res.Limit))
	w.Header().Set("RateLimit-Remaining", fmt.Sprintf("%d", res.Remaining))

	if res.Reset > 0 {
		resetSec := int(math.Ceil(res.Reset.Seconds()))
		w.Header().Set("RateLimit-Reset", fmt.Sprintf("%d", resetSec))
	}

	if !res.Allowed && res.RetryAfter > 0 {
		retrySec := int(math.Ceil(res.RetryAfter.Seconds()))
		w.Header().Set("Retry-After", fmt.Sprintf("%d", retrySec))
	}
}

// WithContext is a helper KeyFunc wrapper that injects a custom context value
// before extracting the key, useful for tracing or tenant isolation.
func WithContext(key string, val interface{}, inner KeyFunc) KeyFunc {
	return func(r *http.Request) string {
		ctx := context.WithValue(r.Context(), key, val)
		r2 := r.WithContext(ctx)
		return inner(r2)
	}
}

func (o Options) keyFunc() KeyFunc {
	if o.KeyFunc == nil {
		return KeyByRemoteAddr()
	}
	return o.KeyFunc
}

func (o Options) resourceFunc() ResourceFunc {
	if o.ResourceFunc == nil {
		return ResourceByPath()
	}
	return o.ResourceFunc
}

func remoteAddrHost(remoteAddr string) string {
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return strings.TrimSpace(remoteAddr)
	}
	return ip
}

func parseTrustedProxies(trustedProxies []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(trustedProxies))
	for _, raw := range trustedProxies {
		s := strings.TrimSpace(raw)
		if s == "" {
			return nil, fmt.Errorf("%w: trusted proxy entry must not be empty", core.ErrConfigInvalid)
		}
		if strings.Contains(s, "/") {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid trusted proxy CIDR %q: %v", core.ErrConfigInvalid, raw, err)
			}
			prefixes = append(prefixes, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid trusted proxy IP %q: %v", core.ErrConfigInvalid, raw, err)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

func isTrustedProxy(addr netip.Addr, prefixes []netip.Prefix) bool {
	addr = addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
