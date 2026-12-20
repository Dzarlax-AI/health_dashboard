package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"health-receiver/internal/api"
	"health-receiver/internal/handler"
	"health-receiver/internal/health"
	"health-receiver/internal/tenants"
	"health-receiver/internal/ui"
)

// Exercise the actual mux, including routes outside the client contract.
// The empty registry cannot open a pool; scope rejection must happen first.
func TestDeviceReaderWriteRoutes(t *testing.T) {
	mgr, err := tenants.NewIsolated(sleepRolloutRegistry{}, "postgres://db.example/health", tenants.CredentialDeriver{
		Current: tenants.SecretVersion{Version: 1, Secret: []byte(strings.Repeat("x", 32))},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	mux := http.NewServeMux()
	ui.New(mgr, nil, false).Register(mux)
	handler.New(mgr, nil, health.HRZones{}).Register(mux)
	registerSleepRollout(mux, mgr, true, nil)
	check := func(method, path string) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("X-API-Key", "hdk_synthetic_reader")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Errorf("%s %s returned %d, want 403", method, path, w.Code)
		}
	}
	doc, err := api.GenerateOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage
	}
	if err := json.Unmarshal(doc, &spec); err != nil {
		t.Fatal(err)
	}
	for path, operations := range spec.Paths {
		for method := range operations {
			if method == "get" && !strings.HasPrefix(path, "/api/admin/") && path != "/api/devices" {
				continue
			}
			if method == "delete" && path == "/api/devices/current" {
				continue
			}
			check(strings.ToUpper(method), strings.ReplaceAll(path, "{device_id}", "00000000-0000-4000-8000-000000000002"))
		}
	}
	for _, path := range []string{"/health", "/health/hourly", "/health/vitals", "/health/workouts", "/health/sleep/v2", "/health/checkpoint"} {
		check("POST", path)
	}
}
