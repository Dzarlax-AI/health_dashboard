package ui

import (
	"encoding/json"
	"testing"
	"time"

	api "health-receiver/internal/api"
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
