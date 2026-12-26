package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

func TestDaytimeSettingsValidatePartialUpdates(t *testing.T) {
	current := storage.NotifyConfig{DaytimeStartHour: 9, DaytimeEndHour: 21}
	for _, clean := range []map[string]string{
		{"report_daytime_enabled": "yes"},
		{"report_daytime_start_hour": "24"},
		{"report_daytime_end_hour": "9"},
		{"report_daytime_start_hour": "-1"},
	} {
		if err := validateDaytimeSettings(clean, current); err == nil {
			t.Fatalf("accepted invalid update: %v", clean)
		}
	}
	if err := validateDaytimeSettings(map[string]string{"report_daytime_start_hour": "22", "report_daytime_end_hour": "7"}, current); err != nil {
		t.Fatalf("overnight window rejected: %v", err)
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		for _, key := range []string{"admin_notify_daytime_title", "admin_notify_daytime_enabled", "admin_notify_daytime_hint", "admin_notify_daytime_start", "admin_notify_daytime_end", "admin_notify_save_error"} {
			if value := health.GetStrings(lang)[key]; value == "" || value == key {
				t.Fatalf("missing %s/%s", lang, key)
			}
		}
	}
}

func TestDaytimeSettingsOnByDefaultAndHoursDerived(t *testing.T) {
	db, schema, cleanup := testTenantDB(t)
	defer cleanup()
	if cfg := db.GetNotifyConfig(storage.NotifyConfig{}); !cfg.DaytimeEnabled || cfg.DaytimeStartHour != 9 || cfg.DaytimeEndHour != 21 {
		t.Fatalf("new tenant settings: %+v", cfg)
	}
	h := &Handler{mgr: &tenants.Manager{}}
	update := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.userSettings(w, requestWithTenant(http.MethodPost, body, db, schema))
		return w
	}
	// Old clients may still post hours: accepted, stored, ignored.
	if w := update(`{"report_daytime_enabled":"false","report_daytime_start_hour":"10","report_daytime_end_hour":"20"}`); w.Code != http.StatusOK {
		t.Fatalf("save status %d: %s", w.Code, w.Body.String())
	}
	w := httptest.NewRecorder()
	h.userSettings(w, requestWithTenant(http.MethodGet, "", db, schema))
	var response clientapi.NotificationSettingsResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.DaytimeEnabled || response.DaytimeStartHour != 9 || response.DaytimeEndHour != 21 {
		t.Fatalf("settings were not preserved: %d %s", w.Code, w.Body.String())
	}
	// Old clients may still post the removed Telegram fields; they are ignored.
	if w := update(`{"telegram_token":"123:legacy","telegram_chat_id":"42"}`); w.Code != http.StatusOK {
		t.Fatalf("legacy telegram fields must be accepted and ignored, status %d: %s", w.Code, w.Body.String())
	}
	if db.GetSettingExists("telegram_token") || db.GetSettingExists("telegram_chat_id") {
		t.Fatal("settings save stored removed Telegram credentials")
	}
}

func TestReaderGenderSetting(t *testing.T) {
	db, schema, cleanup := testTenantDB(t)
	defer cleanup()
	h := &Handler{mgr: &tenants.Manager{}}
	call := func(method, body string) (int, clientapi.NotificationSettingsResponse) {
		w := httptest.NewRecorder()
		h.userSettings(w, requestWithTenant(method, body, db, schema))
		var out clientapi.NotificationSettingsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); method == http.MethodGet && (w.Code != http.StatusOK || err != nil) {
			t.Fatalf("read settings: %d %v", w.Code, err)
		}
		return w.Code, out
	}
	if _, got := call(http.MethodGet, ""); got.ReaderGender != "" {
		t.Fatalf("a gender nobody chose: %q", got.ReaderGender)
	}
	if code, _ := call(http.MethodPost, `{"reader_gender":"other"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown value: %d", code)
	}
	for _, value := range []string{"feminine", ""} {
		if code, _ := call(http.MethodPost, `{"reader_gender":"`+value+`"}`); code != http.StatusOK {
			t.Fatalf("save %q: %d", value, code)
		}
		if _, got := call(http.MethodGet, ""); got.ReaderGender != value || db.GetAIConfig(storage.AIConfig{}).ReaderGender != value {
			t.Fatalf("saved %q, read %q", value, got.ReaderGender)
		}
	}
	cfg := storage.AIConfig{Provider: "gemini", Providers: map[string]storage.AIProviderSettings{"gemini": {APIKey: "k", Model: "m"}}}
	chosen := cfg.Clone()
	chosen.ReaderGender = "feminine"
	if storage.AIInsightGenerationFingerprint(cfg, "en") != storage.AIInsightGenerationFingerprint(chosen, "en") ||
		storage.AIInsightGenerationFingerprint(cfg, "ru") == storage.AIInsightGenerationFingerprint(chosen, "ru") {
		t.Fatal("only texts that show a gender are written anew")
	}
}
