package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MuhFawad1/llm-gateway/internal/config"
)

// primary always fails (retryable 503), so "smart" exercises fallback to secondary.
const testConfig = `
providers:
  primary: {type: mock, fail_first: 1000000}
  secondary: {type: mock}
  cheap: {type: mock}
models:
  smart:
    targets:
      - {provider: primary, model: claude-opus-5-5}
      - {provider: secondary, model: anthropic.claude-opus-5-5}
  fast:
    targets:
      - {provider: cheap, model: claude-haiku-5-5}
  broken:
    targets:
      - {provider: primary, model: claude-opus-5-5}
  auto:
    route: {simple: fast, complex: smart, max_simple_prompt_tokens: 200}
pricing:
  anthropic.claude-opus-5-5: {input: 4.00, output: 20.00}
  claude-haiku-5-5: {input: 0.10, output: 0.50}
teams:
  payments:
    key_env: TEST_KEY_PAYMENTS
    models: [smart, fast, auto]
    requests_per_minute: 1000
  research:
    key_env: TEST_KEY_RESEARCH
    models: ["*"]
    pii: block
  tiny:
    key_env: TEST_KEY_TINY
    models: [fast]
    requests_per_minute: 1
  capped:
    key_env: TEST_KEY_CAPPED
    models: [fast]
    max_request_bytes: 200
    max_tokens: 100
routing:
  attempts_per_target: 1
  backoff: 1ms
  breaker: {failure_threshold: 1000000, cooldown: 1s}
cache:
  enabled: true
`

type gateway struct {
	api, admin *httptest.Server
}

func newGateway(t *testing.T) *gateway {
	t.Helper()
	t.Setenv("TEST_KEY_PAYMENTS", "sk-payments")
	t.Setenv("TEST_KEY_RESEARCH", "sk-research")
	t.Setenv("TEST_KEY_TINY", "sk-tiny")
	t.Setenv("TEST_KEY_CAPPED", "sk-capped")
	cfg, err := config.Parse([]byte(testConfig))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := Build(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err != nil {
		t.Fatal(err)
	}
	g := &gateway{api: httptest.NewServer(srv.Handler()), admin: httptest.NewServer(srv.AdminHandler())}
	t.Cleanup(func() { g.api.Close(); g.admin.Close() })
	return g
}

func (g *gateway) post(t *testing.T, key, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, g.api.URL+"/v1/chat/completions", strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, string(raw)
}

func (g *gateway) metrics(t *testing.T) string {
	t.Helper()
	resp, err := http.Get(g.admin.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return string(raw)
}

func chatBody(model, content string, extra ...string) string {
	fields := append([]string{`"model":"` + model + `"`, `"messages":[{"role":"user","content":"` + content + `"}]`}, extra...)
	return "{" + strings.Join(fields, ",") + "}"
}

func TestAuthentication(t *testing.T) {
	g := newGateway(t)
	if resp, _ := g.post(t, "", chatBody("fast", "hi")); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no key: %d", resp.StatusCode)
	}
	if resp, _ := g.post(t, "sk-wrong", chatBody("fast", "hi")); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong key: %d", resp.StatusCode)
	}
	if resp, body := g.post(t, "sk-tiny", chatBody("smart", "hi")); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "model_not_allowed") {
		t.Errorf("model not allowed: %d %s", resp.StatusCode, body)
	}
	if resp, body := g.post(t, "sk-research", chatBody("does-not-exist", "hi")); resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "model_not_found") {
		t.Errorf("unknown model: %d %s", resp.StatusCode, body)
	}
}

func TestFallbackRoutingAndAccounting(t *testing.T) {
	g := newGateway(t)
	resp, body := g.post(t, "sk-payments", chatBody("smart", "status of txn_1001"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if target := resp.Header.Get("X-LLM-Gateway-Target"); target != "secondary/anthropic.claude-opus-5-5" {
		t.Errorf("served by %q", target)
	}
	if resp.Header.Get("X-Request-ID") == "" {
		t.Error("missing request id")
	}
	metrics := g.metrics(t)
	for _, want := range []string{
		`llm_gateway_fallbacks_total{from="primary/claude-opus-5-5",to="secondary/anthropic.claude-opus-5-5"} 1`,
		`llm_gateway_upstream_requests_total{outcome="503",target="primary/claude-opus-5-5"} 1`,
		`llm_gateway_cost_usd_total{model="anthropic.claude-opus-5-5",team="payments"}`,
		`llm_gateway_requests_total{alias="smart",status="200",team="payments"} 1`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics missing %s", want)
		}
	}
}

func TestAllTargetsFailing(t *testing.T) {
	g := newGateway(t)
	resp, body := g.post(t, "sk-research", chatBody("broken", "hi"))
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "upstream_unavailable") {
		t.Errorf("status %d: %s", resp.StatusCode, body)
	}
}

func TestPIIRedactionAndBlocking(t *testing.T) {
	g := newGateway(t)
	_, body := g.post(t, "sk-payments", chatBody("fast", "email me at jane@example.com, card 4111 1111 1111 1111"))
	if strings.Contains(body, "jane@example.com") || !strings.Contains(body, "[REDACTED:EMAIL]") || !strings.Contains(body, "[REDACTED:CARD_NUMBER]") {
		t.Errorf("upstream saw unredacted data: %s", body)
	}
	if !strings.Contains(g.metrics(t), `llm_gateway_redactions_total{kind="email",team="payments"} 1`) {
		t.Error("redaction not counted")
	}
	resp, body := g.post(t, "sk-research", chatBody("fast", "my SSN is 123-45-6789"))
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "pii_detected") || !strings.Contains(body, "ssn") {
		t.Errorf("block mode: %d %s", resp.StatusCode, body)
	}
}

func TestRateLimit(t *testing.T) {
	g := newGateway(t)
	if resp, _ := g.post(t, "sk-tiny", chatBody("fast", "one")); resp.StatusCode != http.StatusOK {
		t.Fatalf("first: %d", resp.StatusCode)
	}
	resp, body := g.post(t, "sk-tiny", chatBody("fast", "two"))
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" || !strings.Contains(body, `"rpm"`) {
		t.Errorf("second: %d %s retry-after=%q", resp.StatusCode, body, resp.Header.Get("Retry-After"))
	}
}

func TestStreamingWithFallbackBeforeFirstChunk(t *testing.T) {
	g := newGateway(t)
	resp, body := g.post(t, "sk-payments", chatBody("smart", "stream please", `"stream":true`, `"stream_options":{"include_usage":true}`))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d type %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if target := resp.Header.Get("X-LLM-Gateway-Target"); target != "secondary/anthropic.claude-opus-5-5" {
		t.Errorf("target %q", target)
	}
	if !strings.HasSuffix(strings.TrimSpace(body), "data: [DONE]") || !strings.Contains(body, `"finish_reason":"stop"`) || !strings.Contains(body, `"total_tokens"`) {
		t.Errorf("stream body:\n%s", body)
	}
}

func TestTimeToFirstTokenMetric(t *testing.T) {
	g := newGateway(t)
	if resp, _ := g.post(t, "sk-payments", chatBody("smart", "stream please", `"stream":true`)); resp.StatusCode != http.StatusOK {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	// Neither of these sends a chunk, so neither may be observed.
	g.post(t, "sk-payments", chatBody("fast", "not streamed"))
	if resp, _ := g.post(t, "sk-research", chatBody("broken", "stream please", `"stream":true`)); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("broken stream: %d", resp.StatusCode)
	}

	var series []string
	for _, line := range strings.Split(g.metrics(t), "\n") {
		if strings.HasPrefix(line, "llm_gateway_time_to_first_token_seconds_count") {
			series = append(series, line)
		}
	}
	// Labelled with the target that served the stream after the fallback, not the first one tried.
	want := `llm_gateway_time_to_first_token_seconds_count{target="secondary/anthropic.claude-opus-5-5",team="payments"} 1`
	if len(series) != 1 || series[0] != want {
		t.Errorf("time to first token series:\n%s\nwant only:\n%s", strings.Join(series, "\n"), want)
	}
}

func TestCacheForDeterministicRequests(t *testing.T) {
	g := newGateway(t)
	body := chatBody("fast", "cache me", `"temperature":0`)
	first, _ := g.post(t, "sk-payments", body)
	second, _ := g.post(t, "sk-payments", body)
	if first.Header.Get("X-LLM-Gateway-Cache") != "" || second.Header.Get("X-LLM-Gateway-Cache") != "hit" {
		t.Errorf("cache headers: %q then %q", first.Header.Get("X-LLM-Gateway-Cache"), second.Header.Get("X-LLM-Gateway-Cache"))
	}
	if other, _ := g.post(t, "sk-research", body); other.Header.Get("X-LLM-Gateway-Cache") == "hit" {
		t.Error("cache must be partitioned by team")
	}
}

func TestComplexityRouteAndModelList(t *testing.T) {
	g := newGateway(t)
	resp, _ := g.post(t, "sk-payments", chatBody("auto", "short question"))
	if resp.Header.Get("X-LLM-Gateway-Alias") != "fast" {
		t.Errorf("auto routed to %q", resp.Header.Get("X-LLM-Gateway-Alias"))
	}
	req, _ := http.NewRequest(http.MethodGet, g.api.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-payments")
	listResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer listResp.Body.Close()
	raw, _ := io.ReadAll(listResp.Body)
	for _, alias := range []string{`"auto"`, `"fast"`, `"smart"`} {
		if !strings.Contains(string(raw), alias) {
			t.Errorf("models list missing %s: %s", alias, raw)
		}
	}
	if strings.Contains(string(raw), `"broken"`) {
		t.Error("models list must only show allowed aliases")
	}
}

func TestBadRequests(t *testing.T) {
	g := newGateway(t)
	for _, body := range []string{`{not json`, `{"model":"fast"}`, `{"messages":[{"role":"user","content":"x"}]}`} {
		if resp, _ := g.post(t, "sk-payments", body); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", body, resp.StatusCode)
		}
	}
	resp, err := http.Get(g.admin.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("healthz: %v", err)
	}
	_ = resp.Body.Close()
}

func TestTeamRequestLimits(t *testing.T) {
	g := newGateway(t)

	// Within both limits.
	if resp, raw := g.post(t, "sk-capped", chatBody("fast", "hi", `"max_tokens":50`)); resp.StatusCode != http.StatusOK {
		t.Fatalf("within limits: %d %s", resp.StatusCode, raw)
	}

	// Asking for more output tokens than the team allows.
	resp, raw := g.post(t, "sk-capped", chatBody("fast", "hi", `"max_tokens":500`))
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(raw, "max_tokens_exceeded") {
		t.Errorf("max_tokens over limit: %d %s", resp.StatusCode, raw)
	}

	// A body over the team's 200-byte limit, though well under the gateway-wide one.
	big := chatBody("fast", strings.Repeat("x", 300))
	resp, raw = g.post(t, "sk-capped", big)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(raw, "200-byte limit") {
		t.Errorf("body over team limit: %d %s", resp.StatusCode, raw)
	}

	// Teams without limits are unaffected.
	if resp, raw := g.post(t, "sk-payments", big); resp.StatusCode != http.StatusOK {
		t.Errorf("unlimited team: %d %s", resp.StatusCode, raw)
	}

	metrics := g.metrics(t)
	for _, reason := range []string{"max_tokens", "body_too_large"} {
		if !strings.Contains(metrics, `reason="`+reason+`",team="capped"`) {
			t.Errorf("missing rejection metric for %s", reason)
		}
	}
}
