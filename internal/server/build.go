package server

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sort"

	"github.com/MuhFawad1/llm-gateway/internal/cache"
	"github.com/MuhFawad1/llm-gateway/internal/config"
	"github.com/MuhFawad1/llm-gateway/internal/limits"
	"github.com/MuhFawad1/llm-gateway/internal/metrics"
	"github.com/MuhFawad1/llm-gateway/internal/provider"
	"github.com/MuhFawad1/llm-gateway/internal/router"
)

func buildProvider(ctx context.Context, name string, p config.ProviderConfig) (provider.Provider, error) {
	switch p.Type {
	case "anthropic":
		fallback := p.RefusalFallback == nil || *p.RefusalFallback
		key := ""
		if p.APIKeyEnv != "" {
			key = os.Getenv(p.APIKeyEnv)
		}
		return provider.NewAnthropic(ctx, provider.AnthropicConfig{
			Platform: p.Platform, APIKey: key, BaseURL: p.BaseURL, Region: p.Region,
			Project: p.Project, RefusalFallback: fallback,
		})
	case "openai":
		secret := ""
		if p.Auth.Env != "" {
			secret = os.Getenv(p.Auth.Env)
		}
		return provider.NewOpenAICompatible(ctx, provider.OpenAIConfig{
			BaseURL: p.BaseURL, AuthType: p.Auth.Type, Header: p.Auth.Header, Secret: secret,
		}, nil)
	case "mock":
		return provider.NewMock(name, p.FailFirst, p.Latency.Duration), nil
	}
	return nil, fmt.Errorf("provider %s: unknown type %q", name, p.Type)
}

// Build wires a Server from configuration. overrides replaces named providers (tests).
func Build(ctx context.Context, cfg *config.Config, log *slog.Logger, overrides map[string]provider.Provider) (*Server, error) {
	providers := map[string]provider.Provider{}
	for name, p := range cfg.Providers {
		if override, ok := overrides[name]; ok {
			providers[name] = override
			continue
		}
		built, err := buildProvider(ctx, name, p)
		if err != nil {
			return nil, err
		}
		providers[name] = built
	}

	breakers := map[string]*router.Breaker{}
	aliases := map[string]*router.Alias{}
	names := make([]string, 0, len(cfg.Models))
	for alias, a := range cfg.Models {
		names = append(names, alias)
		if a.Route != nil {
			aliases[alias] = &router.Alias{Route: &router.ComplexityRoute{
				Simple: a.Route.Simple, Complex: a.Route.Complex, MaxSimplePromptTokens: a.Route.MaxSimplePromptTokens,
			}}
			continue
		}
		targets := make([]*router.Target, 0, len(a.Targets))
		for _, t := range a.Targets {
			name := t.Provider + "/" + t.Model
			breaker, ok := breakers[name]
			if !ok { // one breaker per upstream, shared by every alias that uses it
				breaker = router.NewBreaker(cfg.Routing.Breaker.FailureThreshold, cfg.Routing.Breaker.Cooldown.Duration, nil)
				breakers[name] = breaker
			}
			targets = append(targets, &router.Target{Name: name, Provider: providers[t.Provider], Model: t.Model, Breaker: breaker})
		}
		aliases[alias] = &router.Alias{Targets: targets}
	}
	sort.Strings(names)

	teams := map[string]*Team{}
	for name, t := range cfg.Teams {
		hash, err := t.KeyHash()
		if err != nil {
			return nil, fmt.Errorf("team %s: %w", name, err)
		}
		allowed := map[string]bool{}
		for _, m := range t.Models {
			allowed[m] = true
		}
		pii := t.PII
		if pii == "" {
			pii = "redact"
		}
		teams[hash] = &Team{
			Name: name, Models: allowed, PII: pii,
			MaxRequestBytes: t.MaxRequestBytes, MaxTokens: t.MaxTokens,
			Policy: limits.Policy{
				RequestsPerMinute: t.RequestsPerMinute,
				DailyTokenBudget:  t.DailyTokenBudget,
				MonthlyBudgetUSD:  t.MonthlyBudgetUSD,
			},
		}
	}

	m := metrics.New()
	s := &Server{
		router:  router.New(aliases, router.Policy{AttemptsPerTarget: cfg.Routing.AttemptsPerTarget, Backoff: cfg.Routing.Backoff.Duration}, m),
		teams:   teams,
		aliases: names,
		limiter: limits.New(nil),
		prices:  cfg.Pricing,
		metrics: m,
		log:     log,
		timeout: cfg.RequestTimeout.Duration,
		maxBody: cfg.MaxBodyBytes,
	}
	if cfg.Cache.Enabled {
		s.cache = cache.New(cfg.Cache.MaxEntries, cfg.Cache.TTL.Duration, nil)
	}
	return s, nil
}
