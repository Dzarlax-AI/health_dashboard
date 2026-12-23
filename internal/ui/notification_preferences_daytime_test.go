package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	clientapi "health-receiver/internal/api"
)

func getPrefs(t *testing.T, target string, h *Handler, ctxReq func(*http.Request) *http.Request) clientapi.NotificationPreferencesResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	h.notificationPreferencesGet(rec, ctxReq(httptest.NewRequest(http.MethodGet, target, nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out clientapi.NotificationPreferencesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNotificationPreferencesDaytimeRules(t *testing.T) {
	db, schema, h := setupStage3UIHandler(t)
	with := func(r *http.Request) *http.Request { return r.WithContext(adminContext(db, schema)) }
	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.notificationPreferencesPut(rec, with(httptest.NewRequest(http.MethodPut, "/api/notifications/preferences", bytes.NewBufferString(body))))
		return rec
	}

	// Default language is the tenant report_lang (en); ?lang=ru localizes.
	en := getPrefs(t, "/api/notifications/preferences", h, with)
	if len(en.DaytimeRules) != 6 || en.DaytimeRules[0].Title != "Sleep analysis update" {
		t.Fatalf("unexpected en rules: %+v", en.DaytimeRules)
	}
	ru := getPrefs(t, "/api/notifications/preferences?lang=ru", h, with)
	want := []string{"sleep_analysis_update", "verdict_change", "illness_signal", "oxygen_drop_held", "oxygen_drop_single", "norm_growth"}
	titles := []string{"Обновление анализа сна", "Смена рекомендации на день", "Признаки, что нужен отдых", "Низкий кислород", "Каждый очень низкий замер кислорода", "Норма активности"}
	if len(ru.DaytimeRules) != len(want) {
		t.Fatalf("rules: %+v", ru.DaytimeRules)
	}
	for i, rule := range ru.DaytimeRules {
		if rule.ID != want[i] || rule.Title != titles[i] || rule.Description == "" || rule.Enabled != (rule.ID != "oxygen_drop_single") {
			t.Fatalf("rule %d: %+v", i, rule)
		}
	}
	if sr := getPrefs(t, "/api/notifications/preferences?lang=sr", h, with); sr.DaytimeRules[1].Title != "Promena preporuke za dan" {
		t.Fatalf("sr: %+v", sr.DaytimeRules)
	}
	if junk := getPrefs(t, "/api/notifications/preferences?lang=fr", h, with); junk.DaytimeRules[0].Title != "Sleep analysis update" {
		t.Fatalf("junk lang must fall back to report_lang: %+v", junk.DaytimeRules)
	}

	// Round trip: PUT returns updated rules and GET agrees.
	rec := put(`{"daytime_rules":{"verdict_change":false}}`)
	// PUT honours ?lang= as well.
	recRU := httptest.NewRecorder()
	h.notificationPreferencesPut(recRU, with(httptest.NewRequest(http.MethodPut, "/api/notifications/preferences?lang=ru", bytes.NewBufferString(`{"daytime_rules":{"verdict_change":false}}`))))
	var ruPut clientapi.NotificationPreferencesResponse
	if err := json.Unmarshal(recRU.Body.Bytes(), &ruPut); err != nil || recRU.Code != http.StatusOK || ruPut.DaytimeRules[0].Title != "Обновление анализа сна" {
		t.Fatalf("PUT lang=ru: %d %s", recRU.Code, recRU.Body.String())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	var updated clientapi.NotificationPreferencesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if !updated.DaytimeRules[0].Enabled || updated.DaytimeRules[1].Enabled {
		t.Fatalf("PUT response: %+v", updated.DaytimeRules)
	}
	if got := db.GetSetting("daytime_rule_verdict_change", ""); got != "false" {
		t.Fatalf("stored %q", got)
	}
	if again := getPrefs(t, "/api/notifications/preferences", h, with); again.DaytimeRules[1].Enabled {
		t.Fatalf("GET after PUT: %+v", again.DaytimeRules)
	}

	// Unknown id is a 400 and writes nothing, even beside a valid id.
	rec = put(`{"daytime_rules":{"sleep_analysis_update":false,"nope":true}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown id status=%d body=%s", rec.Code, rec.Body.String())
	}
	if db.GetSettingExists("daytime_rule_sleep_analysis_update") || db.GetSettingExists("daytime_rule_nope") {
		t.Fatal("rejected request must not write")
	}
}
