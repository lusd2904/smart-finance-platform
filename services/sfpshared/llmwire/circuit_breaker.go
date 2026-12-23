package llmwire

import (
	"sync"
	"time"
)

const (
	// DefaultCircuitFailureThreshold is the default number of consecutive failures
	// within the sliding window required to trip the circuit breaker.
	DefaultCircuitFailureThreshold = 5
	// DefaultCircuitOpenDuration is the default cool-down period while open.
	DefaultCircuitOpenDuration = 60 * time.Second
	// DefaultCircuitWindow is the default sliding window for tracking failures.
	DefaultCircuitWindow = 60 * time.Second
)

// CircuitState represents the current state of a CircuitBreaker.
type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
)

// CircuitBreaker is a lightweight, concurrency-safe sliding-window circuit breaker
// designed to short-circuit calls to degraded LLM gateways after consecutive 5xx/timeouts.
type CircuitBreaker struct {
	mu            sync.Mutex
	threshold     int
	window        time.Duration
	openDuration  time.Duration
	state         CircuitState
	failures      []time.Time
	openUntil     time.Time
	probeInFlight bool
	nowFn         func() time.Time
}

// NewCircuitBreaker creates a CircuitBreaker that opens for openDuration after
// threshold consecutive failures within a sliding window of openDuration.
// Non-positive values fall back to 5 failures / 60s.
func NewCircuitBreaker(threshold int, openDuration time.Duration) *CircuitBreaker {
	if threshold <= 0 {
		threshold = DefaultCircuitFailureThreshold
	}
	if openDuration <= 0 {
		openDuration = DefaultCircuitOpenDuration
	}
	return &CircuitBreaker{
		threshold:    threshold,
		window:       openDuration,
		openDuration: openDuration,
		state:        CircuitClosed,
		nowFn:        time.Now,
	}
}

// NewCircuitBreakerWithWindow creates a CircuitBreaker with an explicit failure
// sliding window separate from the open cool-down duration.
func NewCircuitBreakerWithWindow(threshold int, window, openDuration time.Duration) *CircuitBreaker {
	cb := NewCircuitBreaker(threshold, openDuration)
	if window > 0 {
		cb.window = window
	} else {
		cb.window = DefaultCircuitWindow
	}
	return cb
}

func (cb *CircuitBreaker) ensureDefaultsLocked() {
	if cb.threshold <= 0 {
		cb.threshold = DefaultCircuitFailureThreshold
	}
	if cb.openDuration <= 0 {
		cb.openDuration = DefaultCircuitOpenDuration
	}
	if cb.window <= 0 {
		cb.window = DefaultCircuitWindow
	}
	if cb.state == "" {
		cb.state = CircuitClosed
	}
}

func (cb *CircuitBreaker) now() time.Time {
	if cb.nowFn != nil {
		return cb.nowFn()
	}
	return time.Now()
}

func (cb *CircuitBreaker) pruneFailuresLocked(now time.Time) {
	if len(cb.failures) == 0 {
		return
	}
	cutoff := now.Add(-cb.window)
	keep := 0
	for _, ts := range cb.failures {
		if !ts.Before(cutoff) {
			cb.failures[keep] = ts
			keep++
		}
	}
	cb.failures = cb.failures[:keep]
}

// Allow reports whether a request is permitted to proceed.
// When open, Allow returns false until the open duration elapses, then admits
// a single half-open probe request at a time.
func (cb *CircuitBreaker) Allow() bool {
	if cb == nil {
		return true
	}
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.ensureDefaultsLocked()
	now := cb.now()

	switch cb.state {
	case CircuitClosed:
		return true
	case CircuitOpen:
		if now.Before(cb.openUntil) {
			return false
		}
		cb.state = CircuitHalfOpen
		cb.probeInFlight = true
		return true
	case CircuitHalfOpen:
		if cb.probeInFlight {
			return false
		}
		cb.probeInFlight = true
		return true
	default:
		cb.state = CircuitClosed
		return true
	}
}

// RecordSuccess resets consecutive failures and closes the breaker.
func (cb *CircuitBreaker) RecordSuccess() {
	if cb == nil {
		return
	}
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.ensureDefaultsLocked()
	cb.failures = cb.failures[:0]
	cb.state = CircuitClosed
	cb.openUntil = time.Time{}
	cb.probeInFlight = false
}

// RecordFailure records a gateway failure (e.g., 5xx or timeout) in the sliding
// window and trips the breaker when consecutive failures reach the threshold.
func (cb *CircuitBreaker) RecordFailure() {
	if cb == nil {
		return
	}
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.ensureDefaultsLocked()
	now := cb.now()
	cb.pruneFailuresLocked(now)

	if cb.state == CircuitHalfOpen {
		cb.state = CircuitOpen
		cb.openUntil = now.Add(cb.openDuration)
		cb.probeInFlight = false
		cb.failures = append(cb.failures, now)
		return
	}

	cb.failures = append(cb.failures, now)
	if len(cb.failures) >= cb.threshold {
		cb.state = CircuitOpen
		cb.openUntil = now.Add(cb.openDuration)
		cb.probeInFlight = false
	}
}

// State returns the current breaker state (closed, open, or half_open).
func (cb *CircuitBreaker) State() CircuitState {
	if cb == nil {
		return CircuitClosed
	}
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.ensureDefaultsLocked()
	if cb.state == CircuitOpen && !cb.now().Before(cb.openUntil) {
		return CircuitHalfOpen
	}
	return cb.state
}

// Reset restores the breaker to a clean closed state.
func (cb *CircuitBreaker) Reset() {
	cb.RecordSuccess()
}

// IsCircuitFailureStatus reports whether an HTTP status code represents a gateway
// failure suitable for CircuitBreaker.RecordFailure (0 = network/timeout, 408, or 5xx).
func IsCircuitFailureStatus(statusCode int) bool {
	return statusCode == 0 || statusCode == 408 || statusCode >= 500
}
