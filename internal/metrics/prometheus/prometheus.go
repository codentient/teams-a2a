// Package prometheus provides a Prometheus-backed metrics.Observer.
package prometheus

import (
	"net/http"
	"strconv"
	"time"

	"github.com/codentient/teams-a2a/internal/metrics"
	prometheusclient "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var _ metrics.Observer = (*Adapter)(nil)

// Adapter owns the Prometheus collectors and registry.
type Adapter struct {
	registry     *prometheusclient.Registry
	activities   *prometheusclient.CounterVec
	authFailures *prometheusclient.CounterVec
	turns        *prometheusclient.CounterVec
	turnDuration *prometheusclient.HistogramVec
	firstOutput  *prometheusclient.HistogramVec
	connector    *prometheusclient.HistogramVec
	inFlight     prometheusclient.Gauge
	httpRequests *prometheusclient.CounterVec
	httpDuration *prometheusclient.HistogramVec
	buildInfo    *prometheusclient.GaugeVec
}

// New creates a Prometheus metrics adapter with its own registry.
func New() *Adapter {
	r := prometheusclient.NewRegistry()
	a := &Adapter{
		registry: r,
		activities: prometheusclient.NewCounterVec(prometheusclient.CounterOpts{
			Name: "teams_a2a_activities_total", Help: "Inbound Bot Service activities by route, type and result.",
		}, []string{"route", "type", "result"}),
		authFailures: prometheusclient.NewCounterVec(prometheusclient.CounterOpts{
			Name: "teams_a2a_auth_failures_total", Help: "Rejected inbound requests by HTTP status.",
		}, []string{"status"}),
		turns: prometheusclient.NewCounterVec(prometheusclient.CounterOpts{
			Name: "teams_a2a_turns_total", Help: "Completed agent turns by route and outcome.",
		}, []string{"route", "outcome"}),
		turnDuration: prometheusclient.NewHistogramVec(prometheusclient.HistogramOpts{
			Name: "teams_a2a_turn_duration_seconds", Help: "End-to-end agent turn duration.",
			Buckets: []float64{0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600},
		}, []string{"route"}),
		firstOutput: prometheusclient.NewHistogramVec(prometheusclient.HistogramOpts{
			Name: "teams_a2a_time_to_first_output_seconds", Help: "Time until the agent produced its first answer text.",
			Buckets: []float64{0.25, 0.5, 1, 2, 3, 5, 10, 20, 60},
		}, []string{"route"}),
		connector: prometheusclient.NewHistogramVec(prometheusclient.HistogramOpts{
			Name: "teams_a2a_connector_request_seconds", Help: "Bot Connector API calls by operation and status code.",
			Buckets: prometheusclient.DefBuckets,
		}, []string{"op", "code"}),
		inFlight: prometheusclient.NewGauge(prometheusclient.GaugeOpts{
			Name: "teams_a2a_turns_in_flight", Help: "Agent turns currently running.",
		}),
		httpRequests: prometheusclient.NewCounterVec(prometheusclient.CounterOpts{
			Name: "teams_a2a_http_requests_total", Help: "Bot Service requests to /api/messages by HTTP status.",
		}, []string{"code"}),
		httpDuration: prometheusclient.NewHistogramVec(prometheusclient.HistogramOpts{
			Name: "teams_a2a_http_request_duration_seconds", Help: "Time to answer Bot Service requests to /api/messages.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		}, []string{"code"}),
		buildInfo: prometheusclient.NewGaugeVec(prometheusclient.GaugeOpts{
			Name: "teams_a2a_build_info", Help: "The running gateway version (always 1).",
		}, []string{"version"}),
	}
	r.MustRegister(a.httpRequests, a.httpDuration, a.buildInfo, a.activities, a.authFailures, a.turns, a.turnDuration, a.firstOutput, a.connector, a.inFlight,
		prometheusclient.NewGoCollector(), prometheusclient.NewProcessCollector(prometheusclient.ProcessCollectorOpts{}))
	return a
}

// Handler exposes the adapter's registry for the /metrics endpoint.
func (a *Adapter) Handler() http.Handler {
	return promhttp.HandlerFor(a.registry, promhttp.HandlerOpts{})
}

func (a *Adapter) Activity(route, activityType, result string) {
	a.activities.WithLabelValues(route, activityType, result).Inc()
}

func (a *Adapter) AuthFailure(status string) {
	a.authFailures.WithLabelValues(status).Inc()
}

func (a *Adapter) Turn(route, outcome string, total, firstOutput time.Duration) {
	a.turns.WithLabelValues(route, outcome).Inc()
	a.turnDuration.WithLabelValues(route).Observe(total.Seconds())
	if firstOutput > 0 {
		a.firstOutput.WithLabelValues(route).Observe(firstOutput.Seconds())
	}
}

func (a *Adapter) Connector(op string, status int, d time.Duration) {
	a.connector.WithLabelValues(op, strconv.Itoa(status)).Observe(d.Seconds())
}

func (a *Adapter) InFlight(delta float64) {
	a.inFlight.Add(delta)
}

func (a *Adapter) HTTPRequest(code string, d time.Duration) {
	a.httpRequests.WithLabelValues(code).Inc()
	a.httpDuration.WithLabelValues(code).Observe(d.Seconds())
}

func (a *Adapter) BuildInfo(version string) {
	a.buildInfo.WithLabelValues(version).Set(1)
}
