package core

import "time"

// MetricsCollector is an abstraction for recording rate-limit metrics
type MetricsCollector interface {
	IncAllow()                            // increment allowed requests counter
	IncDeny()                             // increment denied requests counter
	ObserveLatency(elapsed time.Duration) // observe request processing duration
}

// ErrorRecorder is an optional extension of MetricsCollector. A collector that
// implements it is told about every decision the backend failed to make.
type ErrorRecorder interface {
	IncError() // increment backend errors counter
}

// NoopMetrics is a no-op implementation of MetricsCollector.
type NoopMetrics struct{}

func (_ *NoopMetrics) IncAllow()                      {}
func (_ *NoopMetrics) IncDeny()                       {}
func (_ *NoopMetrics) ObserveLatency(_ time.Duration) {}
