package limits

import (
	"testing"
	"time"
)

func TestRequestsPerMinuteRefills(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	l := New(func() time.Time { return now })
	policy := Policy{RequestsPerMinute: 2}
	for i := range 2 {
		if r := l.Admit("payments", policy, 10); r != nil {
			t.Fatalf("request %d rejected: %+v", i+1, r)
		}
	}
	rejection := l.Admit("payments", policy, 10)
	if rejection == nil || rejection.Reason != "rpm" || rejection.RetryAfter <= 0 {
		t.Fatalf("third request: %+v", rejection)
	}
	if l.Admit("research", policy, 10) != nil {
		t.Fatal("teams have separate buckets")
	}
	now = now.Add(30 * time.Second) // 2/min refills one token per 30s
	if l.Admit("payments", policy, 10) != nil {
		t.Fatal("bucket should have refilled")
	}
}

func TestDailyTokensAndMonthlySpend(t *testing.T) {
	now := time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC)
	l := New(func() time.Time { return now })
	policy := Policy{DailyTokenBudget: 1_000, MonthlyBudgetUSD: 5}

	l.Record("team", 900, 1)
	if r := l.Admit("team", policy, 200); r == nil || r.Reason != "daily_tokens" {
		t.Fatalf("expected daily budget rejection, got %+v", r)
	}
	if r := l.Admit("team", policy, 50); r != nil {
		t.Fatalf("small request should fit: %+v", r)
	}
	l.Record("team", 0, 4)
	if r := l.Admit("team", policy, 1); r == nil || r.Reason != "monthly_usd" {
		t.Fatalf("expected monthly spend rejection, got %+v", r)
	}

	now = now.Add(2 * time.Hour) // new day and new month
	if r := l.Admit("team", policy, 900); r != nil {
		t.Fatalf("budgets should reset: %+v", r)
	}
}

func TestUnlimitedPolicy(t *testing.T) {
	l := New(nil)
	for range 1_000 {
		if r := l.Admit("t", Policy{}, 1_000_000); r != nil {
			t.Fatal("zero policy must not limit")
		}
	}
}
