package router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/MuhFawad1/llm-gateway/internal/openai"
	"github.com/MuhFawad1/llm-gateway/internal/provider"
)

type recordingObserver struct{ fallbacks, skipped []string }

func (o *recordingObserver) Attempt(string, error, time.Duration) {}
func (o *recordingObserver) Fallback(from, to string) {
	o.fallbacks = append(o.fallbacks, from+"->"+to)
}
func (o *recordingObserver) Skipped(target string) { o.skipped = append(o.skipped, target) }

func target(name string) *Target {
	return &Target{Name: name, Model: name, Breaker: NewBreaker(2, time.Minute, nil)}
}

func chat(t *testing.T, body string) *openai.ChatRequest {
	t.Helper()
	var c openai.ChatRequest
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	return &c
}

var simple = `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`

func newRouter(obs Observer, aliases map[string]*Alias) *Router {
	r := New(aliases, Policy{AttemptsPerTarget: 2}, obs)
	r.sleep = func(context.Context, time.Duration) error { return nil }
	return r
}

func TestFallsBackAfterRetryableErrors(t *testing.T) {
	a, b := target("api/opus"), target("bedrock/opus")
	obs := &recordingObserver{}
	r := newRouter(obs, map[string]*Alias{"opus": {Targets: []*Target{a, b}}})
	var calls []string
	outcome, err := r.Do(context.Background(), "opus", chat(t, simple), func(_ context.Context, tg *Target) error {
		calls = append(calls, tg.Name)
		if tg == a {
			return &provider.Error{Status: 529, Retryable: true}
		}
		return nil
	}, func() bool { return true })
	if err != nil || outcome.Target != b || outcome.Attempts != 3 {
		t.Fatalf("outcome=%+v err=%v calls=%v", outcome, err, calls)
	}
	if len(obs.fallbacks) != 1 || obs.fallbacks[0] != "api/opus->bedrock/opus" {
		t.Errorf("fallbacks = %v", obs.fallbacks)
	}
	if a.Breaker.State() != Open {
		t.Error("two consecutive failures should open the primary's circuit")
	}
	// Next request skips the open circuit entirely.
	calls = nil
	if _, err := r.Do(context.Background(), "opus", chat(t, simple), func(_ context.Context, tg *Target) error {
		calls = append(calls, tg.Name)
		return nil
	}, func() bool { return true }); err != nil || len(calls) != 1 || calls[0] != "bedrock/opus" {
		t.Errorf("calls = %v, err = %v", calls, err)
	}
	if len(obs.skipped) != 1 {
		t.Errorf("skipped = %v", obs.skipped)
	}
}

func TestClientErrorsDoNotFallBack(t *testing.T) {
	a, b := target("a"), target("b")
	r := newRouter(&recordingObserver{}, map[string]*Alias{"m": {Targets: []*Target{a, b}}})
	calls := 0
	_, err := r.Do(context.Background(), "m", chat(t, simple), func(context.Context, *Target) error {
		calls++
		return &provider.Error{Status: http.StatusBadRequest}
	}, func() bool { return true })
	var upstream *provider.Error
	if !errors.As(err, &upstream) || calls != 1 || a.Breaker.State() != Closed {
		t.Errorf("err=%v calls=%d breaker=%v", err, calls, a.Breaker.State())
	}
}

func TestStartedStreamCannotFallBack(t *testing.T) {
	a, b := target("a"), target("b")
	r := newRouter(&recordingObserver{}, map[string]*Alias{"m": {Targets: []*Target{a, b}}})
	calls := 0
	_, err := r.Do(context.Background(), "m", chat(t, simple), func(context.Context, *Target) error {
		calls++
		return &provider.Error{Status: 502, Retryable: true}
	}, func() bool { return false })
	if err == nil || calls != 1 {
		t.Errorf("err=%v calls=%d", err, calls)
	}
}

func TestComplexityRouting(t *testing.T) {
	cheap, strong := target("cheap"), target("strong")
	r := newRouter(&recordingObserver{}, map[string]*Alias{
		"fast":  {Targets: []*Target{cheap}},
		"smart": {Targets: []*Target{strong}},
		"auto":  {Route: &ComplexityRoute{Simple: "fast", Complex: "smart", MaxSimplePromptTokens: 50}},
	})
	alias, _, _ := r.Resolve("auto", chat(t, simple))
	if alias != "fast" {
		t.Errorf("short prompt routed to %s", alias)
	}
	long := `{"model":"auto","messages":[{"role":"user","content":"` + string(make([]byte, 0)) + repeat("word ", 100) + `"}]}`
	if alias, _, _ = r.Resolve("auto", chat(t, long)); alias != "smart" {
		t.Errorf("long prompt routed to %s", alias)
	}
	withTools := `{"model":"auto","tools":[{"type":"function"}],"messages":[{"role":"user","content":"hi"}]}`
	if alias, _, _ = r.Resolve("auto", chat(t, withTools)); alias != "smart" {
		t.Errorf("tool request routed to %s", alias)
	}
	if _, _, err := r.Resolve("nope", chat(t, simple)); !errors.Is(err, ErrUnknownAlias) {
		t.Errorf("unknown alias: %v", err)
	}
}

func repeat(s string, n int) string {
	out := ""
	for range n {
		out += s
	}
	return out
}

func TestBreakerHalfOpenAllowsOneTrial(t *testing.T) {
	now := time.Unix(0, 0)
	b := NewBreaker(1, 10*time.Second, func() time.Time { return now })
	b.Failure()
	if b.Allow() {
		t.Fatal("open circuit allowed a request")
	}
	now = now.Add(11 * time.Second)
	if !b.Allow() || b.Allow() {
		t.Fatal("half-open must allow exactly one trial")
	}
	b.Failure()
	if b.State() != Open {
		t.Fatal("failed trial must reopen")
	}
	now = now.Add(11 * time.Second)
	b.Allow()
	b.Success()
	if b.State() != Closed || !b.Allow() {
		t.Fatal("successful trial must close")
	}
}

func TestAllCircuitsOpen(t *testing.T) {
	a := target("a")
	a.Breaker.Failure()
	a.Breaker.Failure()
	r := newRouter(&recordingObserver{}, map[string]*Alias{"m": {Targets: []*Target{a}}})
	_, err := r.Do(context.Background(), "m", chat(t, simple), func(context.Context, *Target) error { return nil }, func() bool { return true })
	if !errors.Is(err, ErrNoTargetAvailable) {
		t.Errorf("err = %v", err)
	}
}
