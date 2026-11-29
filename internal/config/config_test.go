package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const minimal = `
providers:
  claude: {type: anthropic, platform: api, api_key_env: ANTHROPIC_API_KEY}
models:
  opus:
    targets: [{provider: claude, model: claude-opus-5-5}]
teams:
  payments:
    key_sha256: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08
    models: [opus]
`

func TestParseAppliesDefaults(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.AdminListen != ":9090" || cfg.RequestTimeout.Duration != 120*time.Second {
		t.Errorf("listeners/timeouts: %+v", cfg)
	}
	if cfg.Routing.AttemptsPerTarget != 2 || cfg.Routing.Breaker.FailureThreshold != 5 {
		t.Errorf("routing defaults: %+v", cfg.Routing)
	}
	hash, err := cfg.Teams["payments"].KeyHash()
	if err != nil || hash != cfg.Teams["payments"].KeySHA256 {
		t.Errorf("hash %q %v", hash, err)
	}
}

func TestValidationReportsEveryProblem(t *testing.T) {
	bad := `
providers:
  a: {type: anthropic, platform: bedrock}
  b: {type: openai}
  c: {type: grpc}
models:
  loop:
    route: {simple: auto2, complex: missing, max_simple_prompt_tokens: 0}
  auto2:
    route: {simple: x, complex: y, max_simple_prompt_tokens: 10}
  empty: {}
  ghost:
    targets: [{provider: nowhere, model: m}]
teams:
  t1: {key_env: A, key_sha256: abc, models: [unknown], pii: shout}
  t2: {key_env: B, max_request_bytes: -1, max_tokens: -5}
`
	_, err := Parse([]byte(bad))
	if err == nil {
		t.Fatal("expected validation errors")
	}
	for _, want := range []string{
		"bedrock needs region", "base_url is required", `unknown type "grpc"`,
		"route must point at aliases with targets", "max_simple_prompt_tokens must be positive",
		"model empty: needs at least one target", `unknown provider "nowhere"`,
		"set exactly one of key_env or key_sha256", "64 lowercase hex", "pii must be", `unknown model "unknown"`,
		"max_request_bytes and max_tokens must not be negative",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestUnknownKeysAreRejected(t *testing.T) {
	if _, err := Parse([]byte(minimal + "\nlisten_port: 80\n")); err == nil || !strings.Contains(err.Error(), "listen_port") {
		t.Errorf("typo accepted: %v", err)
	}
}

func TestInterpolation(t *testing.T) {
	t.Setenv("REGION", "eu-west-1")
	out, err := Interpolate("region: ${REGION}\nproject: ${PROJECT_UNSET:-demo}\n")
	if err != nil || out != "region: eu-west-1\nproject: demo\n" {
		t.Errorf("got %q %v", out, err)
	}
	if _, err := Interpolate("${DEFINITELY_UNSET_VAR}"); err == nil || !strings.Contains(err.Error(), "DEFINITELY_UNSET_VAR") {
		t.Errorf("unset variable: %v", err)
	}
}

func TestLoadAndKeyFromEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.yaml")
	content := strings.Replace(minimal, "key_sha256: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "key_env: TEAM_KEY", 1)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Teams["payments"].KeyHash(); err == nil {
		t.Error("empty key env must fail")
	}
	t.Setenv("TEAM_KEY", "test")
	hash, err := cfg.Teams["payments"].KeyHash()
	if err != nil || hash != "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08" {
		t.Errorf("sha256(test) = %s %v", hash, err)
	}
}
