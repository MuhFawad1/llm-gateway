// Package router resolves model aliases to ordered upstream targets and executes a
// request across them with retries, fallback and circuit breaking.
package router

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/MuhFawad1/llm-gateway/internal/openai"
	"github.com/MuhFawad1/llm-gateway/internal/provider"
)

// Target is one provider + upstream model behind an alias.
type Target struct {
	Name     string // "<provider>/<model>", used in metrics and headers
	Provider provider.Provider
	Model    string
	Breaker  *Breaker
}

// Alias is a client-visible model name: either ordered fallback targets, or a
// complexity route that picks between two other aliases.
type Alias struct {
	Targets []*Target
	Route   *ComplexityRoute
}

// ComplexityRoute sends short, tool-free prompts to a cheaper alias.
type ComplexityRoute struct {
	Simple                string
	Complex               string
	MaxSimplePromptTokens int64
}

// Policy controls retries.
type Policy struct {
	AttemptsPerTarget int
	Backoff           time.Duration
}

// Observer receives routing events (metrics); any method may be a no-op.
type Observer interface {
	Attempt(target string, err error, latency time.Duration)
	Fallback(from, to string)
	Skipped(target string)
}

// Router executes requests for aliases.
type Router struct {
	aliases  map[string]*Alias
	policy   Policy
	observer Observer
	sleep    func(context.Context, time.Duration) error
}

// New builds a router.
func New(aliases map[string]*Alias, policy Policy, observer Observer) *Router {
	if policy.AttemptsPerTarget < 1 {
		policy.AttemptsPerTarget = 1
	}
	return &Router{aliases: aliases, policy: policy, observer: observer, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrUnknownAlias is returned for model names the gateway does not serve.
var ErrUnknownAlias = errors.New("unknown model")

// ErrNoTargetAvailable is returned when every target's circuit is open.
var ErrNoTargetAvailable = errors.New("no upstream available")

// Resolve follows complexity routes to a concrete alias and returns its name and targets.
func (r *Router) Resolve(alias string, chat *openai.ChatRequest) (string, []*Target, error) {
	for range 4 { // bounded: config validation rejects cycles
		a, ok := r.aliases[alias]
		if !ok {
			return "", nil, fmt.Errorf("%w %q", ErrUnknownAlias, alias)
		}
		if a.Route == nil {
			return alias, a.Targets, nil
		}
		if chat.HasTools() || chat.EstimatePromptTokens() > a.Route.MaxSimplePromptTokens {
			alias = a.Route.Complex
		} else {
			alias = a.Route.Simple
		}
	}
	return "", nil, fmt.Errorf("%w %q: routing too deep", ErrUnknownAlias, alias)
}

// Outcome describes which target finally served the request.
type Outcome struct {
	Alias    string
	Target   *Target
	Attempts int
}

func (r *Router) backoff(attempt int) time.Duration {
	if r.policy.Backoff <= 0 {
		return 0
	}
	base := r.policy.Backoff << (attempt - 1)
	return base/2 + rand.N(base/2+1) //nolint:gosec // jitter, not security
}

// Do runs call against the alias's targets in order. A target is retried for retryable
// errors, then the next target is tried. Non-retryable errors (bad request, auth) return
// immediately: they would fail on every target. canFallback=false (a stream already
// started) stops at the first failure.
func (r *Router) Do(ctx context.Context, alias string, chat *openai.ChatRequest,
	call func(context.Context, *Target) error, canFallback func() bool) (*Outcome, error) {
	resolved, targets, err := r.Resolve(alias, chat)
	if err != nil {
		return nil, err
	}
	outcome := &Outcome{Alias: resolved}
	var lastErr error
	var previous *Target
	for _, target := range targets {
		if !target.Breaker.Allow() {
			r.observer.Skipped(target.Name)
			continue
		}
		if previous != nil {
			r.observer.Fallback(previous.Name, target.Name)
		}
		previous = target
		for attempt := 1; attempt <= r.policy.AttemptsPerTarget; attempt++ {
			outcome.Attempts++
			start := time.Now()
			err := call(ctx, target)
			r.observer.Attempt(target.Name, err, time.Since(start))
			if err == nil {
				target.Breaker.Success()
				outcome.Target = target
				return outcome, nil
			}
			lastErr = err
			var upstream *provider.Error
			retryable := errors.As(err, &upstream) && upstream.Retryable
			if retryable {
				target.Breaker.Failure()
			}
			if !retryable || !canFallback() {
				return outcome, err
			}
			if attempt < r.policy.AttemptsPerTarget {
				if err := r.sleep(ctx, r.backoff(attempt)); err != nil {
					return outcome, err
				}
			}
		}
	}
	if lastErr == nil {
		lastErr = ErrNoTargetAvailable
	}
	return outcome, lastErr
}
