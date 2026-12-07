package ui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMonitorSeriesRejectsUnknownKey(t *testing.T) {
	h := &Handler{}
	for _, path := range []string{
		"/api/monitor-series",
		"/api/monitor-series?key=sleep_duration&from=2026-12-01&to=2026-12-07",
		"/api/monitor-series?key=made_up",
	} {
		rec := httptest.NewRecorder()
		h.monitorSeries(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d, want 400", path, rec.Code)
		}
	}
}

func TestMonitorSeriesRejectsInvalidRange(t *testing.T) {
	h := &Handler{}
	for _, path := range []string{
		"/api/monitor-series?key=spo2&from=2026-12-08&to=2026-12-07",
		"/api/monitor-series?key=spo2&from=nope&to=2026-12-07",
		"/api/monitor-series?key=spo2&from=2024-01-01&to=2026-12-07",
	} {
		rec := httptest.NewRecorder()
		h.monitorSeries(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d, want 400", path, rec.Code)
		}
	}
}
