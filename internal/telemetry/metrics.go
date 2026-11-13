// Package telemetry holds the metrics the service exposes to Prometheus.
package telemetry

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Outcomes of an attempt to post to the ledger.
const (
	OutcomePosted   = "posted"
	OutcomeReplayed = "replayed"
	OutcomeRefused  = "refused"
	OutcomeError    = "error"
)

// Metrics owns its registry instead of using the global one, so two
// instances can exist in one process. Tests rely on that.
type Metrics struct {
	registry        *prometheus.Registry
	requestDuration *prometheus.HistogramVec
	postings        *prometheus.CounterVec
	outboxPublished prometheus.Counter
	outboxFailures  prometheus.Counter
}

func NewMetrics() *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		requestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "settle_http_request_duration_seconds",
			Help:    "Time to serve an HTTP request, by route template.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
		}, []string{"method", "route", "status"}),
		postings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "settle_postings_total",
			Help: "Attempts to post to the ledger, by kind and outcome.",
		}, []string{"kind", "outcome"}),
		outboxPublished: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "settle_outbox_published_total",
			Help: "Events relayed to the sink.",
		}),
		outboxFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "settle_outbox_drain_failures_total",
			Help: "Outbox drains that ended in an error.",
		}),
	}
	m.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.requestDuration,
		m.postings,
		m.outboxPublished,
		m.outboxFailures,
	)
	return m
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// ObserveRequest records one served request. The route must be the template
// ("/v1/accounts/:id"), never the path: a label that takes a new value for
// every account id would grow the time series without bound.
func (m *Metrics) ObserveRequest(method, route string, status int, elapsed time.Duration) {
	m.requestDuration.
		WithLabelValues(method, route, strconv.Itoa(status)).
		Observe(elapsed.Seconds())
}

func (m *Metrics) CountPosting(kind, outcome string) {
	m.postings.WithLabelValues(kind, outcome).Inc()
}

// ObserveDrain has the shape of outbox.Observer.
func (m *Metrics) ObserveDrain(published int, err error) {
	m.outboxPublished.Add(float64(published))
	if err != nil {
		m.outboxFailures.Inc()
	}
}

// TrackPending exposes the size of the outbox backlog. The value is read on
// each scrape, so it is as fresh as the scrape and costs nothing between
// them.
func (m *Metrics) TrackPending(read func() float64) {
	m.registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "settle_outbox_pending",
		Help: "Events committed but not yet relayed.",
	}, read))
}
