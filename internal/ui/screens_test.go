package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestScreenCatalogQuery(t *testing.T) {
	cases := map[string]int{
		"": 1, "catalog=1": 1, "catalog=0": 1, "catalog=-3": 1, "catalog=x": 1, "catalog=": 1,
		"catalog=2": 2, "catalog=3": 3, "catalog=4": 4, "catalog=5": 5, "catalog=6": 6, "catalog=7": 7, "catalog=8": 8, "catalog=9": 9, "catalog=10": 10, "catalog=99": 10,
	}
	for raw, want := range cases {
		q, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := screenCatalog(q); got != want {
			t.Errorf("screenCatalog(%q) = %d, want %d", raw, got, want)
		}
	}
}

func TestScreenRegistryMatchesKeys(t *testing.T) {
	for _, key := range clientapi.ScreenKeys {
		spec, ok := screenRegistry[key]
		flagKey := key
		if key == clientapi.ScreenKeyWidget {
			flagKey = clientapi.ScreenKeyToday // the widget is the short form of Today
		}
		if !ok || spec.compose == nil || spec.flag != "screen_config_"+flagKey+"_enabled" || spec.minCatalog < 1 {
			t.Errorf("screen %q: registry entry %+v", key, spec)
		}
	}
	if len(screenRegistry) != len(clientapi.ScreenKeys) {
		t.Errorf("registry has %d screens, ScreenKeys %d", len(screenRegistry), len(clientapi.ScreenKeys))
	}
}
