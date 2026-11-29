// Package limits enforces per-team request rates and token / spend budgets.
//
// State is in memory: correct for a single replica. With several replicas, put the
// counters in a shared store (Redis INCRBY with expiry); see docs/adr/0003.
package limits

import (
	"fmt"
	"sync"
	"time"
)

// Policy is one team's limits; zero means unlimited.
type Policy struct {
	RequestsPerMinute int
	DailyTokenBudget  int64
	MonthlyBudgetUSD  float64
}

// Rejection explains why a request was refused.
type Rejection struct {
	Reason     string // rpm | daily_tokens | monthly_usd
	RetryAfter time.Duration
	Detail     string
}

func (r *Rejection) Error() string { return r.Detail }

type bucket struct {
	tokens float64
	last   time.Time
}

type usage struct {
	day      string
	tokens   int64
	month    string
	spendUSD float64
}

// Limiter tracks every team.
type Limiter struct {
	mu      sync.Mutex
	now     func() time.Time
	buckets map[string]*bucket
	usage   map[string]*usage
}

// New returns a limiter; now may be nil (wall clock).
func New(now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{now: now, buckets: map[string]*bucket{}, usage: map[string]*usage{}}
}

func (l *Limiter) usageFor(team string, now time.Time) *usage {
	u, ok := l.usage[team]
	if !ok {
		u = &usage{}
		l.usage[team] = u
	}
	if day := now.Format("2006-01-02"); u.day != day {
		u.day, u.tokens = day, 0
	}
	if month := now.Format("2006-01"); u.month != month {
		u.month, u.spendUSD = month, 0
	}
	return u
}

// Admit checks budgets and takes one request from the team's token bucket.
// estimatedTokens is the pre-flight prompt estimate.
func (l *Limiter) Admit(team string, p Policy, estimatedTokens int64) *Rejection {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now().UTC()
	u := l.usageFor(team, now)
	if p.MonthlyBudgetUSD > 0 && u.spendUSD >= p.MonthlyBudgetUSD {
		nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		return &Rejection{Reason: "monthly_usd", RetryAfter: nextMonth.Sub(now),
			Detail: fmt.Sprintf("monthly budget of $%.2f reached", p.MonthlyBudgetUSD)}
	}
	if p.DailyTokenBudget > 0 && u.tokens+estimatedTokens > p.DailyTokenBudget {
		tomorrow := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		return &Rejection{Reason: "daily_tokens", RetryAfter: tomorrow.Sub(now),
			Detail: fmt.Sprintf("daily token budget of %d reached", p.DailyTokenBudget)}
	}
	if p.RequestsPerMinute > 0 {
		rate := float64(p.RequestsPerMinute) / 60.0
		b, ok := l.buckets[team]
		if !ok {
			b = &bucket{tokens: float64(p.RequestsPerMinute), last: now}
			l.buckets[team] = b
		}
		b.tokens = min(float64(p.RequestsPerMinute), b.tokens+now.Sub(b.last).Seconds()*rate)
		b.last = now
		if b.tokens < 1 {
			wait := time.Duration((1 - b.tokens) / rate * float64(time.Second))
			return &Rejection{Reason: "rpm", RetryAfter: wait,
				Detail: fmt.Sprintf("rate limit of %d requests per minute", p.RequestsPerMinute)}
		}
		b.tokens--
	}
	return nil
}

// Record adds actual usage after a request completes.
func (l *Limiter) Record(team string, tokens int64, costUSD float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	u := l.usageFor(team, l.now().UTC())
	u.tokens += tokens
	u.spendUSD += costUSD
}
