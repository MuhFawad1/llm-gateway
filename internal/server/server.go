// Package server exposes the OpenAI-compatible API and the admin endpoints.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/MuhFawad1/llm-gateway/internal/cache"
	"github.com/MuhFawad1/llm-gateway/internal/config"
	"github.com/MuhFawad1/llm-gateway/internal/limits"
	"github.com/MuhFawad1/llm-gateway/internal/metrics"
	"github.com/MuhFawad1/llm-gateway/internal/openai"
	"github.com/MuhFawad1/llm-gateway/internal/provider"
	"github.com/MuhFawad1/llm-gateway/internal/redact"
	"github.com/MuhFawad1/llm-gateway/internal/router"
)

// Team is an authenticated tenant.
type Team struct {
	Name   string
	Models map[string]bool
	Policy limits.Policy
	PII    string // redact | block | off
	// MaxRequestBytes and MaxTokens are per-team request limits; 0 means no team limit.
	MaxRequestBytes int64
	MaxTokens       int64
}

// bodyLimit is the smaller of the gateway-wide limit and the team's own limit.
func (t *Team) bodyLimit(gateway int64) int64 {
	if t.MaxRequestBytes > 0 && t.MaxRequestBytes < gateway {
		return t.MaxRequestBytes
	}
	return gateway
}

func (t *Team) allowed(alias string) bool { return t.Models["*"] || t.Models[alias] }

// Server holds the request path's dependencies.
type Server struct {
	router  *router.Router
	teams   map[string]*Team // keyed by SHA-256 of the API key
	aliases []string
	limiter *limits.Limiter
	cache   *cache.LRU
	prices  map[string]config.Price
	metrics *metrics.Metrics
	log     *slog.Logger
	timeout time.Duration
	maxBody int64
}

// Handler is the client-facing API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	mux.HandleFunc("GET /v1/models", s.models)
	return mux
}

// AdminHandler serves health and metrics on a separate, internal-only listener.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) }
	mux.HandleFunc("GET /healthz", ok)
	mux.HandleFunc("GET /readyz", ok)
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.metrics.Registry, promhttp.HandlerOpts{}))
	return mux
}

func requestID(r *http.Request) string {
	if id := r.Header.Get("X-Request-ID"); id != "" && len(id) <= 128 {
		return id
	}
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func (s *Server) authenticate(r *http.Request) *Team {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || key == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(key))
	return s.teams[hex.EncodeToString(sum[:])]
}

func writeError(w http.ResponseWriter, status int, kind, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(openai.ErrorBody{Error: openai.ErrorDetail{Message: message, Type: kind, Code: code}})
}

// event is the single structured log line per request. Prompts and completions are never logged.
type event struct {
	id, team, alias, target, cache string
	status, attempts, redactions   int
	stream, fallback               bool
	usage                          openai.Usage
	cost                           float64
	started                        time.Time
}

func (s *Server) finish(e *event) {
	s.metrics.Requests.WithLabelValues(e.team, e.alias, strconv.Itoa(e.status)).Inc()
	s.log.Info("request",
		"request_id", e.id, "team", e.team, "alias", e.alias, "target", e.target,
		"status", e.status, "stream", e.stream, "attempts", e.attempts, "cache", e.cache,
		"prompt_tokens", e.usage.PromptTokens, "completion_tokens", e.usage.CompletionTokens,
		"cost_usd", math.Round(e.cost*1e6)/1e6, "redactions", e.redactions,
		"refusal_fallback", e.fallback, "duration_ms", time.Since(e.started).Milliseconds(),
	)
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	team := s.authenticate(r)
	if team == nil {
		writeError(w, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "missing or invalid API key")
		return
	}
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
	}
	data := []model{}
	for _, alias := range s.aliases {
		if team.allowed(alias) {
			data = append(data, model{ID: alias, Object: "model", OwnedBy: "llm-gateway"})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	e := &event{id: requestID(r), started: time.Now(), team: "-", alias: "-"}
	w.Header().Set("X-Request-ID", e.id)
	defer s.finish(e)
	fail := func(status int, kind, code, message string) {
		e.status = status
		writeError(w, status, kind, code, message)
	}

	team := s.authenticate(r)
	if team == nil {
		fail(http.StatusUnauthorized, "authentication_error", "invalid_api_key", "missing or invalid API key")
		return
	}
	e.team = team.Name

	var raw map[string]json.RawMessage
	var chat openai.ChatRequest
	limit := team.bodyLimit(s.maxBody)
	body := http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(body)
	if err := decoder.Decode(&raw); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.metrics.Rejections.WithLabelValues(team.Name, "body_too_large").Inc()
			fail(http.StatusRequestEntityTooLarge, "invalid_request_error", "body_too_large",
				fmt.Sprintf("request body is larger than the %d-byte limit", limit))
			return
		}
		fail(http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body is not valid JSON")
		return
	}
	encoded, _ := json.Marshal(raw)
	if err := json.Unmarshal(encoded, &chat); err != nil || chat.Model == "" || len(chat.Messages) == 0 {
		fail(http.StatusBadRequest, "invalid_request_error", "invalid_request", "model and messages are required")
		return
	}
	e.alias, e.stream = chat.Model, chat.Stream
	if requested, ok := chat.MaxOutputTokens(); ok && team.MaxTokens > 0 && requested > team.MaxTokens {
		s.metrics.Rejections.WithLabelValues(team.Name, "max_tokens").Inc()
		fail(http.StatusBadRequest, "invalid_request_error", "max_tokens_exceeded",
			fmt.Sprintf("max_tokens %d is above team %s's limit of %d", requested, team.Name, team.MaxTokens))
		return
	}
	if !team.allowed(chat.Model) {
		fail(http.StatusForbidden, "permission_error", "model_not_allowed",
			fmt.Sprintf("team %s may not use model %s", team.Name, chat.Model))
		return
	}

	if team.PII != "off" {
		findings := redact.Findings{}
		for i := range chat.Messages {
			_ = chat.Messages[i].MapText(func(text string) string { return redact.Scan(text, findings) })
		}
		e.redactions = findings.Total()
		for kind, count := range findings {
			s.metrics.Redactions.WithLabelValues(team.Name, string(kind)).Add(float64(count))
		}
		if team.PII == "block" && findings.Total() > 0 {
			s.metrics.Rejections.WithLabelValues(team.Name, "pii").Inc()
			fail(http.StatusBadRequest, "invalid_request_error", "pii_detected",
				"request contains sensitive data: "+strings.Join(findings.Kinds(), ", "))
			return
		}
	}

	if rejection := s.limiter.Admit(team.Name, team.Policy, chat.EstimatePromptTokens()); rejection != nil {
		s.metrics.Rejections.WithLabelValues(team.Name, rejection.Reason).Inc()
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(rejection.RetryAfter.Seconds()))))
		fail(http.StatusTooManyRequests, "rate_limit_error", rejection.Reason, rejection.Detail)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()
	if chat.Stream {
		s.stream(ctx, w, e, team, &chat, raw)
		return
	}
	s.complete(ctx, w, e, team, &chat, raw)
}

func cacheKey(team string, chat *openai.ChatRequest, raw map[string]json.RawMessage) string {
	fields := make(map[string]json.RawMessage, len(raw))
	for k, v := range raw {
		fields[k] = v
	}
	messages, _ := json.Marshal(chat.Messages) // the redacted messages
	fields["messages"] = messages
	canonical, _ := json.Marshal(fields) // map keys marshal in sorted order
	sum := sha256.Sum256(append([]byte(team+"\x00"), canonical...))
	return hex.EncodeToString(sum[:])
}

func (s *Server) complete(ctx context.Context, w http.ResponseWriter, e *event, team *Team,
	chat *openai.ChatRequest, raw map[string]json.RawMessage) {
	key := ""
	if s.cache != nil && chat.Temperature != nil && *chat.Temperature == 0 {
		key = cacheKey(team.Name, chat, raw)
		if body, ok := s.cache.Get(key); ok {
			s.metrics.Cache.WithLabelValues("hit").Inc()
			e.cache, e.status = "hit", http.StatusOK
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-LLM-Gateway-Cache", "hit")
			_, _ = w.Write(body)
			return
		}
		s.metrics.Cache.WithLabelValues("miss").Inc()
		e.cache = "miss"
	}

	var result *provider.Result
	outcome, err := s.router.Do(ctx, chat.Model, chat, func(ctx context.Context, t *router.Target) error {
		res, err := t.Provider.Complete(ctx, provider.Request{Model: t.Model, Chat: chat, Raw: raw})
		if err == nil {
			result = res
		}
		return err
	}, func() bool { return true })
	if outcome != nil {
		e.attempts = outcome.Attempts
	}
	if err != nil {
		s.upstreamFailure(w, e, err)
		return
	}
	s.account(e, team, outcome, result.Model, result.Usage, result.ServedByFallback)
	if key != "" {
		s.cache.Put(key, result.Body)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-LLM-Gateway-Target", outcome.Target.Name)
	w.Header().Set("X-LLM-Gateway-Alias", outcome.Alias)
	e.status = http.StatusOK
	_, _ = w.Write(result.Body)
}

func (s *Server) stream(ctx context.Context, w http.ResponseWriter, e *event, team *Team,
	chat *openai.ChatRequest, raw map[string]json.RawMessage) {
	sw := newSSEWriter(w)
	var result *provider.StreamResult
	var current string // the target being tried
	outcome, err := s.router.Do(ctx, chat.Model, chat, func(ctx context.Context, t *router.Target) error {
		current = t.Name
		w.Header().Set("X-LLM-Gateway-Target", t.Name) // sent with the first chunk
		res, err := t.Provider.Stream(ctx, provider.Request{Model: t.Model, Chat: chat, Raw: raw}, sw)
		if err == nil {
			result = res
		}
		return err
	}, func() bool { return !sw.Started() })
	if outcome != nil {
		e.attempts = outcome.Attempts
	}
	// No fallback happens once a chunk is out, so the last target tried is the one that sent it.
	// Recorded even if the stream breaks later: the first token did reach the client.
	if first, ok := sw.FirstChunkAt(); ok {
		s.metrics.TimeToFirstToken.WithLabelValues(team.Name, current).Observe(first.Sub(e.started).Seconds())
	}
	if err != nil {
		if !sw.Started() {
			w.Header().Del("X-LLM-Gateway-Target")
			s.upstreamFailure(w, e, err)
			return
		}
		e.status = http.StatusBadGateway // headers already sent as 200; report in-stream
		sw.WriteError(err.Error())
		return
	}
	s.account(e, team, outcome, result.Model, result.Usage, result.ServedByFallback)
	sw.Done()
	e.status = http.StatusOK
}

func (s *Server) price(models ...string) (config.Price, bool) {
	for _, m := range models {
		if p, ok := s.prices[m]; ok {
			return p, true
		}
	}
	return config.Price{}, false
}

func (s *Server) account(e *event, team *Team, outcome *router.Outcome, model string, usage openai.Usage, fallback bool) {
	e.alias, e.target, e.usage, e.fallback = outcome.Alias, outcome.Target.Name, usage, fallback
	if model == "" {
		model = outcome.Target.Model
	}
	if price, ok := s.price(model, outcome.Target.Model); ok {
		e.cost = (float64(usage.PromptTokens)*price.Input + float64(usage.CompletionTokens)*price.Output) / 1e6
		s.metrics.CostUSD.WithLabelValues(team.Name, model).Add(e.cost)
	}
	s.metrics.Tokens.WithLabelValues(team.Name, model, "prompt").Add(float64(usage.PromptTokens))
	s.metrics.Tokens.WithLabelValues(team.Name, model, "completion").Add(float64(usage.CompletionTokens))
	if fallback {
		s.metrics.RefusalFallbacks.WithLabelValues(model).Inc()
	}
	s.limiter.Record(team.Name, usage.PromptTokens+usage.CompletionTokens, e.cost)
}

func (s *Server) upstreamFailure(w http.ResponseWriter, e *event, err error) {
	var upstream *provider.Error
	switch {
	case errors.Is(err, router.ErrUnknownAlias):
		e.status = http.StatusNotFound
		writeError(w, e.status, "invalid_request_error", "model_not_found", err.Error())
	case errors.Is(err, provider.ErrUnsupported):
		e.status = http.StatusBadRequest
		writeError(w, e.status, "invalid_request_error", "unsupported", err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		e.status = http.StatusGatewayTimeout
		writeError(w, e.status, "api_error", "timeout", "upstream did not answer in time")
	case errors.As(err, &upstream) && !upstream.Retryable &&
		(upstream.Status == http.StatusBadRequest || upstream.Status == http.StatusNotFound ||
			upstream.Status == http.StatusUnprocessableEntity):
		e.status = upstream.Status
		writeError(w, e.status, "invalid_request_error", "upstream_rejected", upstream.Message)
	case errors.As(err, &upstream) && !upstream.Retryable:
		// 401/403 from an upstream is a gateway credential problem, not the client's.
		e.status = http.StatusBadGateway
		writeError(w, e.status, "api_error", "upstream_rejected", "upstream rejected the gateway's request")
	default:
		e.status = http.StatusServiceUnavailable
		writeError(w, e.status, "api_error", "upstream_unavailable", "all upstream targets failed: "+err.Error())
	}
}
