package prometheus_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	prometheusadapter "github.com/codentient/teams-a2a/internal/metrics/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

func TestAdapterObservationsAndHandler(t *testing.T) {
	m := prometheusadapter.New()
	m.Activity("support", "message", "accepted")
	m.AuthFailure("401")
	m.Turn("support", "success", 2*time.Second, 500*time.Millisecond)
	m.Turn("support", "failure", 3*time.Second, 0)
	m.Connector("reply", http.StatusAccepted, 1500*time.Millisecond)
	m.InFlight(2)
	m.InFlight(-0.5)
	m.HTTPRequest("200", 250*time.Millisecond)
	m.BuildInfo("1.2.3")

	recorder := httptest.NewRecorder()
	m.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metrics handler returned status %d", recorder.Code)
	}
	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(recorder.Body.String()))
	if err != nil {
		t.Fatalf("parse metrics response: %v", err)
	}

	assertCounter(t, families, "teams_a2a_activities_total", map[string]string{"route": "support", "type": "message", "result": "accepted"}, 1)
	assertCounter(t, families, "teams_a2a_auth_failures_total", map[string]string{"status": "401"}, 1)
	assertCounter(t, families, "teams_a2a_turns_total", map[string]string{"route": "support", "outcome": "success"}, 1)
	assertHistogramCount(t, families, "teams_a2a_turn_duration_seconds", map[string]string{"route": "support"}, 2)
	assertHistogramCount(t, families, "teams_a2a_time_to_first_output_seconds", map[string]string{"route": "support"}, 1)
	assertHistogramCount(t, families, "teams_a2a_connector_request_seconds", map[string]string{"op": "reply", "code": "202"}, 1)
	assertCounter(t, families, "teams_a2a_http_requests_total", map[string]string{"code": "200"}, 1)
	assertHistogramCount(t, families, "teams_a2a_http_request_duration_seconds", map[string]string{"code": "200"}, 1)

	inFlight := findMetric(t, families, "teams_a2a_turns_in_flight", nil)
	if got := inFlight.GetGauge().GetValue(); got != 1.5 {
		t.Errorf("in-flight gauge = %v, want 1.5", got)
	}
	buildInfo := findMetric(t, families, "teams_a2a_build_info", map[string]string{"version": "1.2.3"})
	if got := buildInfo.GetGauge().GetValue(); got != 1 {
		t.Errorf("build info gauge = %v, want 1", got)
	}
}

func assertCounter(t *testing.T, families map[string]*dto.MetricFamily, name string, labels map[string]string, want float64) {
	t.Helper()
	if got := findMetric(t, families, name, labels).GetCounter().GetValue(); got != want {
		t.Errorf("%s counter = %v, want %v", name, got, want)
	}
}

func assertHistogramCount(t *testing.T, families map[string]*dto.MetricFamily, name string, labels map[string]string, want uint64) {
	t.Helper()
	if got := findMetric(t, families, name, labels).GetHistogram().GetSampleCount(); got != want {
		t.Errorf("%s sample count = %d, want %d", name, got, want)
	}
}

func findMetric(t *testing.T, families map[string]*dto.MetricFamily, name string, labels map[string]string) *dto.Metric {
	t.Helper()
	family, ok := families[name]
	if !ok {
		t.Fatalf("metrics response lacks %s", name)
	}
	for _, metric := range family.Metric {
		if len(metric.Label) != len(labels) {
			continue
		}
		matches := true
		for _, label := range metric.Label {
			if labels[label.GetName()] != label.GetValue() {
				matches = false
				break
			}
		}
		if matches {
			return metric
		}
	}
	t.Fatalf("metrics response lacks %s with labels %v", name, labels)
	return nil
}
