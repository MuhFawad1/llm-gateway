package router

import (
	"sync"
	"time"
)

// BreakerState is the circuit state of one upstream target.
type BreakerState int

const (
	// Closed lets requests through.
	Closed BreakerState = iota
	// Open rejects requests until the cooldown has passed.
	Open
	// HalfOpen lets a single trial request through.
	HalfOpen
)

// Breaker opens after consecutive failures, so a failing upstream is skipped instead of
// adding its timeout to every request; after the cooldown one trial request decides.
type Breaker struct {
	mu        sync.Mutex
	threshold int
	cooldown  time.Duration
	now       func() time.Time
	failures  int
	state     BreakerState
	openedAt  time.Time
	trialOut  bool
}

// NewBreaker builds a breaker; now may be nil (wall clock).
func NewBreaker(threshold int, cooldown time.Duration, now func() time.Time) *Breaker {
	if now == nil {
		now = time.Now
	}
	if threshold < 1 {
		threshold = 1
	}
	return &Breaker{threshold: threshold, cooldown: cooldown, now: now}
}

// Allow reports whether a request may go to this target now.
func (b *Breaker) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case Open:
		if b.now().Sub(b.openedAt) < b.cooldown {
			return false
		}
		b.state = HalfOpen
		b.trialOut = true
		return true
	case HalfOpen:
		if b.trialOut {
			return false
		}
		b.trialOut = true
		return true
	default:
		return true
	}
}

// Success records a successful call and closes the circuit.
func (b *Breaker) Success() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures, b.state, b.trialOut = 0, Closed, false
}

// Failure records a failed call; it opens the circuit at the threshold or after a failed trial.
func (b *Breaker) Failure() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures++
	if b.state == HalfOpen || b.failures >= b.threshold {
		b.state, b.openedAt, b.trialOut = Open, b.now(), false
	}
}

// State returns the current state (for metrics).
func (b *Breaker) State() BreakerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}
