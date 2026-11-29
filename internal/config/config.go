// Package config loads and validates the gateway configuration.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration accepts Go duration strings in YAML ("200ms", "30s").
type Duration struct{ time.Duration }

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	d.Duration = parsed
	return nil
}

// Config is the whole gateway configuration.
type Config struct {
	Listen         string                    `yaml:"listen"`
	AdminListen    string                    `yaml:"admin_listen"`
	RequestTimeout Duration                  `yaml:"request_timeout"`
	MaxBodyBytes   int64                     `yaml:"max_body_bytes"`
	Providers      map[string]ProviderConfig `yaml:"providers"`
	Models         map[string]AliasConfig    `yaml:"models"`
	Pricing        map[string]Price          `yaml:"pricing"`
	Teams          map[string]TeamConfig     `yaml:"teams"`
	Routing        RoutingConfig             `yaml:"routing"`
	Cache          CacheConfig               `yaml:"cache"`
}

// ProviderConfig is one upstream API.
type ProviderConfig struct {
	Type            string     `yaml:"type"`     // anthropic | openai | mock
	Platform        string     `yaml:"platform"` // anthropic: api | bedrock | vertex
	APIKeyEnv       string     `yaml:"api_key_env"`
	BaseURL         string     `yaml:"base_url"`
	Region          string     `yaml:"region"`
	Project         string     `yaml:"project"`
	RefusalFallback *bool      `yaml:"refusal_fallback"`
	Auth            AuthConfig `yaml:"auth"` // openai
	FailFirst       int64      `yaml:"fail_first"`
	Latency         Duration   `yaml:"latency"`
}

// AuthConfig authenticates an OpenAI-compatible upstream.
type AuthConfig struct {
	Type   string `yaml:"type"` // none | bearer | api_key_header | google_adc
	Header string `yaml:"header"`
	Env    string `yaml:"env"`
}

// AliasConfig is a client-visible model name.
type AliasConfig struct {
	Targets []TargetConfig `yaml:"targets"`
	Route   *RouteConfig   `yaml:"route"`
}

// TargetConfig is a provider and the upstream model id on it.
type TargetConfig struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
}

// RouteConfig picks between two aliases by request complexity.
type RouteConfig struct {
	Simple                string `yaml:"simple"`
	Complex               string `yaml:"complex"`
	MaxSimplePromptTokens int64  `yaml:"max_simple_prompt_tokens"`
}

// Price is USD per million tokens for one upstream model.
type Price struct {
	Input  float64 `yaml:"input"`
	Output float64 `yaml:"output"`
}

// TeamConfig is a tenant: its key, allowed models, limits and PII policy.
type TeamConfig struct {
	KeyEnv            string   `yaml:"key_env"`
	KeySHA256         string   `yaml:"key_sha256"`
	Models            []string `yaml:"models"`
	RequestsPerMinute int      `yaml:"requests_per_minute"`
	DailyTokenBudget  int64    `yaml:"daily_token_budget"`
	MonthlyBudgetUSD  float64  `yaml:"monthly_budget_usd"`
	PII               string   `yaml:"pii"` // redact (default) | block | off
	// MaxRequestBytes tightens max_body_bytes for this team (0 = gateway default).
	MaxRequestBytes int64 `yaml:"max_request_bytes"`
	// MaxTokens rejects requests that ask for more output tokens than this (0 = no team limit).
	MaxTokens int64 `yaml:"max_tokens"`
}

// RoutingConfig controls retries and circuit breaking.
type RoutingConfig struct {
	AttemptsPerTarget int      `yaml:"attempts_per_target"`
	Backoff           Duration `yaml:"backoff"`
	Breaker           struct {
		FailureThreshold int      `yaml:"failure_threshold"`
		Cooldown         Duration `yaml:"cooldown"`
	} `yaml:"breaker"`
}

// CacheConfig controls the exact-match response cache (temperature 0 only).
type CacheConfig struct {
	Enabled    bool     `yaml:"enabled"`
	TTL        Duration `yaml:"ttl"`
	MaxEntries int      `yaml:"max_entries"`
}

var envPattern = regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)(?::-([^}]*))?\}`)

// Interpolate expands ${VAR} and ${VAR:-default}; an unset variable without a default is an error.
func Interpolate(text string) (string, error) {
	var missing []string
	out := envPattern.ReplaceAllStringFunc(text, func(match string) string {
		groups := envPattern.FindStringSubmatch(match)
		if value, ok := os.LookupEnv(groups[1]); ok {
			return value
		}
		if strings.Contains(match, ":-") {
			return groups[2]
		}
		missing = append(missing, groups[1])
		return ""
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("unset environment variables: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

// Load reads, interpolates, decodes (unknown keys are errors) and validates a config file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // path is the operator's -config flag
	if err != nil {
		return nil, err
	}
	text, err := Interpolate(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return Parse([]byte(text))
}

// Parse decodes and validates YAML that has already been interpolated.
func Parse(data []byte) (*Config, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	cfg := &Config{}
	if err := decoder.Decode(cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.AdminListen == "" {
		c.AdminListen = ":9090"
	}
	if c.RequestTimeout.Duration == 0 {
		c.RequestTimeout.Duration = 120 * time.Second
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = 2 << 20
	}
	if c.Routing.AttemptsPerTarget == 0 {
		c.Routing.AttemptsPerTarget = 2
	}
	if c.Routing.Backoff.Duration == 0 {
		c.Routing.Backoff.Duration = 200 * time.Millisecond
	}
	if c.Routing.Breaker.FailureThreshold == 0 {
		c.Routing.Breaker.FailureThreshold = 5
	}
	if c.Routing.Breaker.Cooldown.Duration == 0 {
		c.Routing.Breaker.Cooldown.Duration = 30 * time.Second
	}
	if c.Cache.TTL.Duration == 0 {
		c.Cache.TTL.Duration = 10 * time.Minute
	}
	if c.Cache.MaxEntries == 0 {
		c.Cache.MaxEntries = 10_000
	}
}

var hexKey = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Validate reports every configuration problem at once.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if len(c.Providers) == 0 || len(c.Models) == 0 || len(c.Teams) == 0 {
		add("providers, models and teams must all be configured")
	}
	for name, p := range c.Providers {
		switch p.Type {
		case "anthropic":
			if !slices.Contains([]string{"", "api", "bedrock", "vertex"}, p.Platform) {
				add("provider %s: unknown platform %q", name, p.Platform)
			}
			if p.Platform == "bedrock" && p.Region == "" {
				add("provider %s: bedrock needs region", name)
			}
			if p.Platform == "vertex" && (p.Region == "" || p.Project == "") {
				add("provider %s: vertex needs region and project", name)
			}
		case "openai":
			if p.BaseURL == "" {
				add("provider %s: base_url is required", name)
			}
			if !slices.Contains([]string{"", "none", "bearer", "api_key_header", "google_adc"}, p.Auth.Type) {
				add("provider %s: unknown auth type %q", name, p.Auth.Type)
			}
			if (p.Auth.Type == "bearer" || p.Auth.Type == "api_key_header") && p.Auth.Env == "" {
				add("provider %s: auth %s needs env", name, p.Auth.Type)
			}
		case "mock":
		default:
			add("provider %s: unknown type %q", name, p.Type)
		}
	}
	for alias, a := range c.Models {
		switch {
		case a.Route != nil && len(a.Targets) > 0:
			add("model %s: use targets or route, not both", alias)
		case a.Route != nil:
			for _, ref := range []string{a.Route.Simple, a.Route.Complex} {
				target, ok := c.Models[ref]
				if !ok || target.Route != nil {
					add("model %s: route must point at aliases with targets, got %q", alias, ref)
				}
			}
			if a.Route.MaxSimplePromptTokens <= 0 {
				add("model %s: max_simple_prompt_tokens must be positive", alias)
			}
		case len(a.Targets) == 0:
			add("model %s: needs at least one target", alias)
		}
		for _, t := range a.Targets {
			if _, ok := c.Providers[t.Provider]; !ok {
				add("model %s: unknown provider %q", alias, t.Provider)
			}
			if t.Model == "" {
				add("model %s: target on %s has no model", alias, t.Provider)
			}
		}
	}
	for team, t := range c.Teams {
		if (t.KeyEnv == "") == (t.KeySHA256 == "") {
			add("team %s: set exactly one of key_env or key_sha256", team)
		}
		if t.KeySHA256 != "" && !hexKey.MatchString(t.KeySHA256) {
			add("team %s: key_sha256 must be 64 lowercase hex characters", team)
		}
		if !slices.Contains([]string{"", "redact", "block", "off"}, t.PII) {
			add("team %s: pii must be redact, block or off", team)
		}
		if t.MaxRequestBytes < 0 || t.MaxTokens < 0 {
			add("team %s: max_request_bytes and max_tokens must not be negative", team)
		}
		for _, m := range t.Models {
			if _, ok := c.Models[m]; !ok && m != "*" {
				add("team %s: unknown model %q", team, m)
			}
		}
	}
	for model, p := range c.Pricing {
		if p.Input < 0 || p.Output < 0 {
			add("pricing %s: prices must not be negative", model)
		}
	}
	return errors.Join(errs...)
}

// KeyHash returns the SHA-256 (hex) of the team's API key; keys never sit in memory as plaintext config.
func (t TeamConfig) KeyHash() (string, error) {
	if t.KeySHA256 != "" {
		return t.KeySHA256, nil
	}
	key := os.Getenv(t.KeyEnv)
	if key == "" {
		return "", fmt.Errorf("environment variable %s is empty", t.KeyEnv)
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]), nil
}
