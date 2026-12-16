// Package metrics exposes Prometheus metrics (RFC §4i) at /metrics: request rate/latency/error by
// module+severity, SSE connections, outbox lag, queue depth, per-provider success/latency, and the
// LEDGER-IMBALANCE gauge that must ALWAYS read 0 (the single most important alarm). The same
// signals are reshaped into /admin/ops/* JSON for the in-app admin dashboards (§7e.i).
package metrics

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "servd_http_requests_total",
		Help: "HTTP requests by route template, method, status and SV-severity.",
	}, []string{"route", "method", "status", "severity"})

	httpLatency = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "servd_http_request_duration_seconds",
		Help:    "HTTP request latency by route template and method.",
		Buckets: prometheus.DefBuckets,
	}, []string{"route", "method"})

	sseConnections = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "servd_sse_connections",
		Help: "Currently open SSE connections.",
	})

	outboxLag = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "servd_outbox_pending",
		Help: "Unpublished outbox events (should trend to 0).",
	})

	queueDepth = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "servd_queue_depth",
		Help: "Pending jobs by queue.",
	}, []string{"queue"})

	providerCalls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "servd_provider_calls_total",
		Help: "External provider calls by capability, impl and outcome.",
	}, []string{"capability", "impl", "outcome"})

	providerLatency = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "servd_provider_call_duration_seconds",
		Help:    "Provider call latency by capability and impl.",
		Buckets: prometheus.DefBuckets,
	}, []string{"capability", "impl"})

	// ledgerImbalance MUST always read 0. Any non-zero value is a sev-1 alarm (RFC §6d.iii, §4i).
	ledgerImbalance = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "servd_ledger_imbalance",
		Help: "Sum of all journal line amounts that failed to balance. MUST be 0.",
	})
)

func init() {
	prometheus.MustRegister(
		httpRequests, httpLatency, sseConnections, outboxLag,
		queueDepth, providerCalls, providerLatency, ledgerImbalance,
	)
	ledgerImbalance.Set(0)
}

// Handler is the /metrics endpoint (Prometheus text exposition).
func Handler() gin.HandlerFunc {
	h := promhttp.Handler()
	return func(c *gin.Context) { h.ServeHTTP(c.Writer, c.Request) }
}

// Middleware records request count + latency per route. Severity is filled from the SV-code's
// severity written into the gin context by ResponseUtil (empty for success is fine).
func Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		sev, _ := c.Get("sv_severity")
		sevStr, _ := sev.(string)
		httpRequests.WithLabelValues(route, c.Request.Method, strconv.Itoa(c.Writer.Status()), sevStr).Inc()
		httpLatency.WithLabelValues(route, c.Request.Method).Observe(time.Since(start).Seconds())
	}
}

// --- gauges/counters the rest of the platform updates ---

func SSEOpened()           { sseConnections.Inc() }
func SSEClosed()           { sseConnections.Dec() }
func SetOutboxLag(n int64) { outboxLag.Set(float64(n)) }
func SetQueueDepth(queue string, n int64) {
	queueDepth.WithLabelValues(queue).Set(float64(n))
}
func ProviderCall(capability, impl, outcome string, d time.Duration) {
	providerCalls.WithLabelValues(capability, impl, outcome).Inc()
	providerLatency.WithLabelValues(capability, impl).Observe(d.Seconds())
}

// SetLedgerImbalance records the imbalance gauge (should always be 0). The ledger reconciliation
// job sets this; anything non-zero pages someone.
func SetLedgerImbalance(v int64) { ledgerImbalance.Set(float64(v)) }
