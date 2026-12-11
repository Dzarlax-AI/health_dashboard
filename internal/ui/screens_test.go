package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	clientapi "health-receiver/internal/api"
)

func serveScreen(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/screens/{key}", (&Handler{}).screen)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func TestScreenUnknownKeyIsStandard404(t *testing.T) {
	rec := serveScreen(t, "/api/screens/not_a_screen")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == "" {
		t.Fatalf("error envelope %q (%v)", rec.Body.String(), err)
	}
}

// Without the profile setting screen_config_sleep_enabled=true the sleep screen
// is disabled, with an empty blocks array, so clients keep their built-in screen.
func TestSleepScreenIsDisabledWithoutSetting(t *testing.T) {
	rec := serveScreen(t, "/api/screens/sleep?lang=ru")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("cache control %q", got)
	}
	var view clientapi.ScreenView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Key != "sleep" || view.Enabled || view.Blocks == nil || len(view.Blocks) != 0 {
		t.Fatalf("view %+v", view)
	}
	if err := view.Validate(); err != nil {
		t.Fatal(err)
	}
}
