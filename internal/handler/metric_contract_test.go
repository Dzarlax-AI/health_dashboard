package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"health-receiver/internal/metriccontract"
)

func TestMetricContractProbeAndInvalidWrite(t *testing.T) {
	h := &Handler{}
	for _, contract := range []string{"", "2"} {
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		expected := "1"
		if contract != "" {
			req.Header.Set(metriccontract.Header, contract)
			expected = contract
		}
		w := httptest.NewRecorder()
		h.health(w, req)
		if w.Code != http.StatusOK || w.Header().Get(metriccontract.Header) != expected {
			t.Fatalf("probe contract=%q response=%d headers=%v", contract, w.Code, w.Header())
		}
	}

	for _, invalid := range []string{
		`{"data":{"metrics":[{"name":"height","units":"m","data":[]}]}}`,
		`{"data":{"metrics":[{"name":"height","units":"cm","grain":"sample_start","data":[]}]}}`,
		`{"data":{"metrics":[{"name":"distance_swimming","units":"km","grain":"sample_start","data":[]}]}}`,
		`{"data":{"metrics":[{"name":"six_min_walk_distance","units":"m","grain":"sample_start","data":[]}]}}`,
		`{"data":{"metrics":[{"name":"__healthkit_archive_sample:distance_swimming","units":"km","data":[]}]}}`,
		`{"data":{"metrics":[{"name":"distance_swimming","units":"km","grain":"hour_sum","data":[{"date":"2026-11-01 00:15:00 +0100","qty":0.25}]}]}}`,
		`{"data":{"metrics":[{"name":"distance_swimming","units":"km","grain":"hour_sum","data":[{"date":"2026-11-01 00:00:00.5 +0100","qty":0.25}]}]}}`,
		`{"data":{"metrics":[{"name":"height","units":"m","grain":"sample_start","data":[{"date":"2026-11-01  1:00:00 +0100","qty":1.8}]}]}}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/health", strings.NewReader(invalid))
		req.Header.Set(metriccontract.Header, "2")
		w := httptest.NewRecorder()
		h.health(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid contract 2 write returned %d", w.Code)
		}
	}
	valid := []byte(`{"data":{"metrics":[{"name":"distance_swimming","units":"km","grain":"hour_sum","data":[{"date":"2026-11-01 00:00:00 +0100","source":"Watch","qty":0.25}]}]}}`)
	if err := validateCurrentMetricPayload(valid); err != nil {
		t.Fatal(err)
	}
	points, err := parseMetricPoints(valid)
	if err != nil || len(points) != 1 || points[0].Qty != .25 {
		t.Fatalf("v2 envelope is unreadable by the established processor: %+v, %v", points, err)
	}
}

func TestMetricWireDoesNotAcceptInternalOriginMarkers(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/health", nil)
	request.Header.Set("Content-Type", "application/json; metrics-contract=2")
	if got := metricContentType(request, metriccontract.Legacy); got != "application/json" {
		t.Fatalf("legacy media type = %q", got)
	}
	request.Header.Set("Content-Type", "apple-health-import; catalog=1")
	if got := metricContentType(request, metriccontract.Legacy); got != "" {
		t.Fatalf("legacy claimed archive provenance = %q", got)
	}
	if got := extractPoints("__healthkit_archive_sample:distance_swimming", "km", []byte(`{"date":"2026-11-01 00:00:00 +0100","qty":1}`)); len(got) != 0 {
		t.Fatalf("reserved metric was accepted: %+v", got)
	}
}

func TestMetricContractValidatesNewHealthKitKeys(t *testing.T) {
	const date = "2026-11-01 07:30:00 +0100"
	valid := []string{
		`{"name":"breathing_disturbances","units":"count/hr","grain":"sample_start","data":[{"date":"` + date + `","qty":3}]}`,
		`{"name":"workout_effort_score","units":"appleEffortScore","grain":"sample_start","data":[{"date":"` + date + `","qty":6}]}`,
		`{"name":"estimated_workout_effort_score","units":"appleEffortScore","grain":"sample_start","data":[{"date":"` + date + `","qty":5.5}]}`,
		`{"name":"basal_body_temperature","units":"degC","grain":"sample_start","data":[{"date":"` + date + `","qty":36.4}]}`,
		`{"name":"menstrual_flow","units":"ordinal","grain":"event_start","data":[{"date":"` + date + `","qty":2}]}`,
		`{"name":"menstrual_cycle_start","units":"count","grain":"event_start","data":[{"date":"` + date + `","qty":1}]}`,
		`{"name":"intermenstrual_bleeding","units":"count","grain":"event_start","data":[{"date":"` + date + `","qty":1}]}`,
		`{"name":"ovulation_test_result","units":"ordinal","grain":"event_start","data":[{"date":"` + date + `","qty":0}]}`,
		`{"name":"symptom_headache","units":"ordinal","grain":"event_start","data":[{"date":"` + date + `","qty":3}]}`,
		`{"name":"mood_valence","units":"valence","grain":"sample_start","data":[{"date":"` + date + `","qty":-0.4}]}`,
		`{"name":"mood_valence_daily","units":"valence","grain":"sample_start","data":[{"date":"` + date + `","qty":0.8}]}`,
	}
	for _, metric := range valid {
		body := `{"data":{"metrics":[` + metric + `]}}`
		if err := validateCurrentMetricPayload([]byte(body)); err != nil {
			t.Errorf("%s rejected: %v", metric, err)
		}
	}
	invalid := []string{
		// Known live key without a grain, or with the wrong grain or unit.
		`{"name":"symptom_headache","units":"ordinal","data":[]}`,
		`{"name":"symptom_headache","units":"ordinal","grain":"sample_start","data":[]}`,
		`{"name":"symptom_headache","units":"count","grain":"event_start","data":[]}`,
		`{"name":"menstrual_flow","units":"score","grain":"event_start","data":[]}`,
		`{"name":"mood_valence","units":"ordinal","grain":"sample_start","data":[]}`,
		`{"name":"mood_valence","units":"valence","grain":"event_start","data":[]}`,
		`{"name":"basal_body_temperature","units":"degF","grain":"sample_start","data":[]}`,
		`{"name":"breathing_disturbances","units":"count/hr","data":[]}`,
		// A key outside the catalog still must not claim a grain.
		`{"name":"symptom_invented","units":"ordinal","grain":"event_start","data":[]}`,
		// Observations still need a parseable date and a quantity.
		`{"name":"symptom_headache","units":"ordinal","grain":"event_start","data":[{"date":"` + date + `"}]}`,
		`{"name":"mood_valence","units":"valence","grain":"sample_start","data":[{"date":"2026-11-01","qty":0.1}]}`,
	}
	for _, metric := range invalid {
		body := `{"data":{"metrics":[` + metric + `]}}`
		if err := validateCurrentMetricPayload([]byte(body)); err == nil {
			t.Errorf("%s was accepted", metric)
		}
	}
	// Established event counters keep sending no grain and keep working.
	legacy := `{"data":{"metrics":[{"name":"high_heart_rate_event","units":"count","data":[{"date":"` + date + `","qty":1}]}]}}`
	if err := validateCurrentMetricPayload([]byte(legacy)); err != nil {
		t.Fatalf("established event counter rejected: %v", err)
	}
}

func TestNewHealthKitPointsKeepOrdinalsAndNegativeValence(t *testing.T) {
	body := []byte(`{"data":{"metrics":[
		{"name":"mood_valence","units":"valence","grain":"sample_start","data":[{"date":"2026-11-01 07:30:00 +0100","source":"Health","qty":-0.4}]},
		{"name":"symptom_headache","units":"ordinal","grain":"event_start","data":[{"date":"2026-11-01 08:00:00 +0100","source":"Health","qty":0},{"date":"2026-11-01 09:00:00 +0100","source":"Health","qty":9}]}
	]}}`)
	points, err := parseMetricPoints(body)
	if err != nil {
		t.Fatal(err)
	}
	points = filterImpossible(points)
	if len(points) != 2 || points[0].MetricName != "mood_valence" || points[0].Qty != -0.4 ||
		points[1].MetricName != "symptom_headache" || points[1].Qty != 0 {
		t.Fatalf("points after the quality gate = %+v", points)
	}
}
