// Package metrics defines the gateway's Prometheus metrics.
package metrics

import (
	"errors"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/MuhFawad1/llm-gateway/internal/provider"
)

// Metrics holds every collector, registered on its own registry.
type Metrics struct {
	Registry         *prometheus.Registry
	Requests         *prometheus.CounterVec
	UpstreamRequests *prometheus.CounterVec
	UpstreamLatency  *prometheus.HistogramVec
	Tokens           *prometheus.CounterVec
	CostUSD          *prometheus.CounterVec
	Fallbacks        *prometheus.CounterVec
	RefusalFallbacks *prometheus.CounterVec
	CircuitSkips     *prometheus.CounterVec
	Rejections       *prometheus.CounterVec
	Redactions       *prometheus.CounterVec
	Cache            *prometheus.CounterVec
	TimeToFirstToken *prometheus.HistogramVec
}

// New creates and registers the collectors.
func New() *Metrics {
	m := &Metrics{
		Registry: prometheus.NewRegistry(),
		Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_requests_total", Help: "Client requests by team, model alias and HTTP status.",
		}, []string{"team", "alias", "status"}),
		UpstreamRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_upstream_requests_total", Help: "Upstream calls by target and outcome.",
		}, []string{"target", "outcome"}),
		UpstreamLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "llm_gateway_upstream_duration_seconds", Help: "Upstream call latency.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 4, 8, 15, 30, 60, 120},
		}, []string{"target"}),
		Tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_tokens_total", Help: "Tokens by team, upstream model and direction.",
		}, []string{"team", "model", "direction"}),
		CostUSD: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_cost_usd_total", Help: "Estimated spend by team and upstream model.",
		}, []string{"team", "model"}),
		Fallbacks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_fallbacks_total", Help: "Requests moved from one target to the next.",
		}, []string{"from", "to"}),
		RefusalFallbacks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_refusal_fallbacks_total", Help: "Responses served by a provider-side fallback model after a refusal.",
		}, []string{"model"}),
		CircuitSkips: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_circuit_open_skips_total", Help: "Targets skipped because their circuit was open.",
		}, []string{"target"}),
		Rejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_rejections_total", Help: "Requests refused by limits or policy.",
		}, []string{"team", "reason"}),
		Redactions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_redactions_total", Help: "Sensitive values redacted from prompts.",
		}, []string{"team", "kind"}),
		Cache: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "llm_gateway_cache_lookups_total", Help: "Response cache lookups.",
		}, []string{"result"}),
		TimeToFirstToken: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "llm_gateway_time_to_first_token_seconds",
			Help:    "Streamed requests: time from the gateway receiving the request to sending the first chunk.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 15, 30},
		}, []string{"team", "target"}),
	}
	m.Registry.MustRegister(
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.Requests, m.UpstreamRequests, m.UpstreamLatency, m.Tokens, m.CostUSD, m.Fallbacks,
		m.RefusalFallbacks, m.CircuitSkips, m.Rejections, m.Redactions, m.Cache, m.TimeToFirstToken,
	)
	return m
}

// Attempt implements router.Observer.
func (m *Metrics) Attempt(target string, err error, latency time.Duration) {
	outcome := "ok"
	var upstream *provider.Error
	switch {
	case err == nil:
	case errors.As(err, &upstream):
		outcome = strconv.Itoa(upstream.Status)
	default:
		outcome = "error"
	}
	m.UpstreamRequests.WithLabelValues(target, outcome).Inc()
	m.UpstreamLatency.WithLabelValues(target).Observe(latency.Seconds())
}

// Fallback implements router.Observer.
func (m *Metrics) Fallback(from, to string) { m.Fallbacks.WithLabelValues(from, to).Inc() }

// Skipped implements router.Observer.
func (m *Metrics) Skipped(target string) { m.CircuitSkips.WithLabelValues(target).Inc() }
