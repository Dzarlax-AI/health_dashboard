package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	api "health-receiver/internal/api"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

// Clients re-read Today the moment an upload is acknowledged. Until the upload
// is calculated the answer must say so, or they wait the settled two minutes.
func TestTodayInsightsReportUpdatingAfterLiveUpload(t *testing.T) {
	f := screenReadsFixture(t)
	if err := f.db.SaveSettings(map[string]string{storage.SettingTodayInsightsB1PreviewEnabled: "true"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/today-insights?lang=en", "/api/today-insights?lang=en&include_today=catalog5"} {
		read := func() api.TodayInsightsResponse {
			t.Helper()
			var r api.TodayInsightsResponse
			if err := json.Unmarshal(f.get(t, path), &r); err != nil {
				t.Fatal(err)
			}
			return r
		}
		f.db.MarkLiveUpload(time.Time{})
		before := read()
		if before.Generation.State == storage.DailyInsightStateGenerating {
			t.Fatalf("%s: updating without an upload", path)
		}
		f.db.MarkLiveUpload(time.Now())
		release := f.db.HoldLiveRefresh()
		during := read()
		g := during.Generation
		if g.State != storage.DailyInsightStateGenerating || g.NarrativeMode != storage.TodayInsightsB1NarrativeModePreview || g.RetryAfterSeconds != todayUpdatingRetrySeconds {
			t.Fatalf("%s: generation while updating: %+v", path, g)
		}
		if during.DailyInsightSnapshot == nil || during.Primary.Title != before.Primary.Title || (during.Verdict == nil) != (before.Verdict == nil) {
			t.Fatalf("%s: facts must stay while updating", path)
		}
		release()
		f.db.MarkLiveUpload(time.Now().Add(-storage.LiveRefreshWindow))
		if got := read().Generation.State; got != before.Generation.State {
			t.Fatalf("%s: state after the window %q, want %q", path, got, before.Generation.State)
		}
	}
}

// The first upload of the day finds no calculated day yet. Released clients wait
// a minute after an error, so the answer is the latest day and "ask again soon".
func TestTodayInsightsDuringFirstUploadOfDay(t *testing.T) {
	f := screenReadsFixture(t)
	if err := f.db.SaveSettings(map[string]string{storage.SettingTodayInsightsB1PreviewEnabled: "true", screenFlag(api.ScreenKeyToday): "true"}); err != nil {
		t.Fatal(err)
	}
	status := func(path string) (int, api.TodayInsightsResponse) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-API-Key", "screen-reads")
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		var resp api.TodayInsightsResponse
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
		}
		return w.Code, resp
	}
	// The profile's day moves on while the calculated data stays where it was.
	latest := f.db.Today()
	if err := f.db.SaveSettings(map[string]string{"timezone": "Etc/GMT-14"}); err != nil {
		t.Fatal(err)
	}
	if f.db.Today() == latest {
		if err := f.db.SaveSettings(map[string]string{"timezone": "Etc/GMT+12"}); err != nil {
			t.Fatal(err)
		}
	}
	if f.db.Today() == latest {
		t.Fatal("the fixture needs a profile day without data")
	}
	for _, path := range []string{"/api/today-insights?lang=ru", "/api/today-insights?lang=ru&include_today=briefing", "/api/today-insights?lang=ru&include_today=catalog5"} {
		f.db.MarkLiveUpload(time.Time{})
		if code, _ := status(path); code != http.StatusServiceUnavailable {
			t.Fatalf("%s without an upload: HTTP %d", path, code)
		}
		f.db.MarkLiveUpload(time.Now())
		code, r := status(path)
		if code != http.StatusOK {
			t.Fatalf("%s during the first upload: HTTP %d", path, code)
		}
		if g := r.Generation; g.State != storage.DailyInsightStateGenerating || g.NarrativeMode != storage.TodayInsightsB1NarrativeModePreview || g.FreshForSnapshot || g.RetryAfterSeconds != firstUploadRetrySeconds {
			t.Fatalf("%s: generation %+v", path, g)
		}
		if r.Date != latest {
			t.Fatalf("%s: date %s, want the day of the data %s", path, r.Date, latest)
		}
		if v := r.Verdict; v == nil || v.State != "updating" || v.Title == "" || v.Reason == "" || v.Action != nil || v.Readiness != nil {
			t.Fatalf("%s: verdict %+v", path, r.Verdict)
		}
		if r.Primary.NextStep != nil || r.Primary.Title != r.Verdict.Title || len(r.Domains)+len(r.Findings)+len(r.Lines)+len(r.Changes) != 0 || r.DayStory != nil || r.AIInsight != nil || r.Evening != nil {
			t.Fatalf("%s: the previous day speaks for today: %+v", path, r)
		}
		if strings.Contains(path, "include_today") != (r.Briefing != nil) || r.Briefing != nil && r.Briefing.Date != r.Date {
			t.Fatalf("%s: capture %v", path, r.Briefing != nil)
		}
		if b := r.Briefing; b != nil && (b.DailyDecision != nil || b.TodayGuidance != nil || b.ReadinessTip != "" || b.Verdict != nil || b.AIInsight != "") {
			t.Fatalf("%s: the capture still advises for the previous day", path)
		}
		if want := insight.DayPart(f.db.LocalTimeContext(t.Context(), time.Now())); r.Verdict.DayPart != want {
			t.Fatalf("%s: day part %q, want %q of the profile", path, r.Verdict.DayPart, want)
		}
		if strings.Contains(path, "catalog5") {
			if r.Screen == nil || r.Screen.Date != latest || !slices.ContainsFunc(r.Screen.Blocks, func(b api.ScreenBlock) bool { return b.ID == "today.verdict" }) {
				t.Fatalf("%s: the screen would fall back to the old layout", path)
			}
		}
	}
	f.db.MarkLiveUpload(time.Now().Add(-storage.LiveRefreshWindow))
	if code, _ := status("/api/today-insights?lang=ru&include_today=catalog5"); code != http.StatusServiceUnavailable {
		t.Fatalf("after the window: HTTP %d", code)
	}
}
