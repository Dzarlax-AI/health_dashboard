package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	api "health-receiver/internal/api"
	"health-receiver/internal/storage"
)

func TestRecentWorkoutAloneIsNotAnAttentionFinding(t *testing.T) {
	f := screenReadsFixture(t)
	ctx := t.Context()
	now := time.Now().UTC()
	if _, err := f.admin.Exec(ctx, `insert into workouts(external_id,name,start_time,end_time,duration_sec) values('synthetic-session','Tennis',$1,$2,1800)`, now.Add(-36*time.Hour), now.Add(-36*time.Hour+30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.db.BuildTodayInsightSnapshot(ctx, "en", now)
	if err != nil || snapshot == nil || snapshot.WorkoutLink == nil || snapshot.RecentWorkout != nil {
		t.Fatalf("wrong historical workout context: %v", err)
	}
	if err := f.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeySection): "true"}); err != nil {
		t.Fatal(err)
	}
	const path = "/api/screens/section?section=activity&days=7&lang=en&catalog="
	for _, cat := range []string{"2", "3", "4", "5"} {
		var view api.ScreenView
		if err := json.Unmarshal(f.get(t, path+cat), &view); err != nil {
			t.Fatal(err)
		}
		if cat == "5" {
			if view.Workouts == nil || len(view.Workouts.Sessions) != 1 || view.Workouts.Sessions[0].ID != snapshot.WorkoutLink.ID {
				t.Fatal("activity target missing")
			}
		} else if view.Workouts != nil {
			t.Fatal("unexpected catalog upgrade")
		}
	}
	var web api.SectionResponse
	if err := json.Unmarshal(f.get(t, "/api/section/activity?lang=en"), &web); err != nil || web.Workouts == nil || len(web.Workouts.Sessions) != 1 || web.Workouts.Sessions[0].ID != snapshot.WorkoutLink.ID {
		t.Fatal("web target missing", err)
	}
	other := screenReadsFixture(t)
	if _, err := other.admin.Exec(ctx, `insert into workouts(external_id,name,start_time,end_time,duration_sec) values('synthetic-session','Tennis',$1,$2,1800)`, now.Add(-36*time.Hour), now.Add(-36*time.Hour+30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var private api.SectionResponse
	if err := json.Unmarshal(other.get(t, "/api/section/activity?lang=en"), &private); err != nil || private.Workouts == nil || len(private.Workouts.Sessions) != 1 || private.Workouts.Sessions[0].ID == snapshot.WorkoutLink.ID {
		t.Fatal("session keys must be scoped to each profile", err)
	}
	var response api.TodayInsightsResponse
	if err := json.Unmarshal(f.get(t, "/api/today-insights?lang=en"), &response); err != nil {
		t.Fatal(err)
	}
	for _, finding := range response.Findings {
		if finding.Key == "recent_workout" {
			t.Fatal("ordinary workout rendered as a warning")
		}
	}
}

func TestTodayScreenRouteAndDecisionInputs(t *testing.T) {
	routes, screen := screenReadsFixture(t), screenReadsFixture(t)
	const path = "/api/screens/today?lang=en&days=90&section=sleep&catalog="
	read := func(catalog string) api.ScreenView {
		t.Helper()
		var view api.ScreenView
		if err := json.Unmarshal(screen.get(t, path+catalog), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if read("2").Enabled {
		t.Fatal("flag off enabled Today")
	}
	if err := screen.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyToday): "true"}); err != nil {
		t.Fatal(err)
	}
	if read("1").Enabled {
		t.Fatal("catalog 1 enabled Today")
	}
	routes.get(t, "/api/health-briefing?lang=en")
	routes.get(t, "/api/today-insights?lang=en")
	view := read("2")
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || view.Range != nil || len(view.Params) != 0 || view.Hero == nil || view.Hero.RingRow == nil || len(view.Hero.RingRow.Items) != 3 {
		t.Fatalf("Today envelope %+v", view)
	}
	if len(view.Blocks) < 3 || view.Blocks[0].Callout == nil || view.Blocks[len(view.Blocks)-1].InsightSlot == nil || view.Blocks[len(view.Blocks)-1].InsightSlot.Slot != "today" || !slices.ContainsFunc(view.Blocks, func(b api.ScreenBlock) bool { return b.ID == "today.monitor" }) {
		t.Fatalf("Today body %+v", view.Blocks)
	}
	want := slices.Compact(metricsOf(routes.journalSet(t)))
	got := slices.Compact(metricsOf(screen.journalSet(t)))
	if !slices.Contains(want, "insight_day") || !slices.Contains(want, "today_briefing") || !slices.Equal(want, got) {
		t.Fatalf("decision metrics: routes %v, Today %v", want, got)
	}
	for _, catalog := range []string{"3", "4", "5", "6", "7", "99"} {
		v := read(catalog)
		expected, index := 5, 1
		if catalog == "99" {
			expected = api.ScreenCatalogMax
		} else if catalog == "7" {
			expected = 7
		} else if catalog == "6" {
			expected = 6
		}
		if catalog == "4" {
			expected = 4
		}
		if catalog == "3" {
			expected, index = 3, len(v.Blocks)-1
		}
		if err := v.ValidateCatalog(expected); err != nil || index < 0 || index >= len(v.Blocks) || v.Blocks[index].ID != "today.insight" {
			t.Fatalf("catalog %s: invalid overview position or response: %v", catalog, err)
		}
	}
	failed := screenReadsFixture(t)
	if err := failed.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyToday): "true"}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(metricsOf(failed.journalSet(t)), "insight_day") {
		t.Fatal("failure fixture already has an insight_day receipt")
	}
	// Reject the first receipt. The shared read must report the error and
	// still queue the same capture for the worker.
	if _, err := failed.admin.Exec(t.Context(), `
		CREATE SEQUENCE insight_receipt_attempt;
		CREATE FUNCTION reject_first_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('insight_receipt_attempt') = 1 THEN RAISE EXCEPTION 'briefing receipt refused'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER reject_first_receipt BEFORE INSERT ON hdbt_decision_inputs
		FOR EACH ROW WHEN (NEW.metric = 'insight_day') EXECUTE FUNCTION reject_first_receipt()`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, path+"2", nil)
	req.Header.Set("X-API-Key", "screen-reads")
	w := httptest.NewRecorder()
	failed.mux.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("required read failure returned %d", w.Code)
	}
	if !slices.Contains(metricsOf(failed.journalSet(t)), "insight_day") {
		t.Fatal("missing insight_day receipt after briefing failure")
	}
}

func TestTodayBundle(t *testing.T) {
	f := screenReadsFixture(t)
	read := func(option string) api.TodayInsightsResponse {
		t.Helper()
		var response api.TodayInsightsResponse
		if err := json.Unmarshal(f.get(t, "/api/today-insights?lang=en"+option), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	if old := read(""); old.Briefing != nil || old.Screen != nil {
		t.Fatal("legacy response changed")
	}
	if off := read("&include_today=catalog5"); off.Screen != nil || off.Briefing == nil {
		t.Fatal("disabled screen should fall back to the same capture")
	}
	if err := f.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyToday): "true"}); err != nil {
		t.Fatal(err)
	}
	if web := read("&include_today=briefing"); web.Screen != nil || web.Briefing == nil || web.Date != web.Briefing.Date {
		t.Fatal("web capture")
	}
	bundle := read("&include_today=catalog5")
	if bundle.Briefing == nil || bundle.Screen == nil || bundle.Screen.Date != bundle.Date || bundle.Date != bundle.Briefing.Date || bundle.Screen.Catalog != 5 {
		t.Fatal("inconsistent Today composition")
	}
	if err := bundle.Screen.ValidateCatalog(5); err != nil {
		t.Fatal(err)
	}
}

// The widget is on exactly when Today is, and shows Today's own values.
func TestWidgetScreenFollowsToday(t *testing.T) {
	f := screenReadsFixture(t)
	read := func(path string) api.ScreenView {
		t.Helper()
		var view api.ScreenView
		if err := json.Unmarshal(f.get(t, path), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if read("/api/screens/widget?lang=en&catalog=5").Enabled {
		t.Fatal("the widget is on without Today")
	}
	if err := f.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyToday): "true"}); err != nil {
		t.Fatal(err)
	}
	if read("/api/screens/widget?lang=en&catalog=1").Enabled {
		t.Fatal("catalog 1 enabled the widget")
	}
	widget, today := read("/api/screens/widget?lang=en&catalog=5"), read("/api/screens/today?lang=en&catalog=5")
	if err := widget.ValidateCatalog(5); err != nil {
		t.Fatal(err)
	}
	if !widget.Enabled || widget.Key != api.ScreenKeyWidget || widget.Hero == nil || widget.Hero.RingRow == nil || len(widget.Hero.RingRow.Items) != 3 {
		t.Fatalf("widget envelope %+v", widget)
	}
	energy, ring := widget.Hero.RingRow.Items[0], today.Hero.RingRow.Items[0]
	if energy.ValueText != ring.ValueText || energy.AsOf != ring.AsOf {
		t.Fatalf("widget energy %+v, Today %+v", energy, ring)
	}
	if len(widget.Blocks) == 0 || widget.Blocks[0].ID != "widget.activity" || widget.Blocks[0].RingRow.Items[1].AsOf != "" {
		t.Fatalf("exercise before any was recorded %+v", widget.Blocks)
	}
	day := time.Now().UTC()
	yesterday, older := day.AddDate(0, 0, -1).Format(time.DateOnly), day.AddDate(0, 0, -2).Format(time.DateOnly)
	id, err := f.db.InsertRaw(storage.Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.InsertPoints(id, []storage.MetricPoint{
		{MetricName: "apple_exercise_time", Units: "min", Date: older + " 10:00:00 +0000", Qty: 90, Source: "Watch"},
		{MetricName: "apple_exercise_time", Units: "min", Date: yesterday + " 10:00:00 +0000", Qty: 30, Source: "Watch"},
		{MetricName: "apple_exercise_time", Units: "min", Date: yesterday + " 11:00:00 +0000", Qty: 12, Source: "Watch"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.UpsertRecentCache([]string{older, yesterday}, false); err != nil {
		t.Fatal(err)
	}
	// The newest day with exercise keeps its own sum and date.
	minutes := read("/api/screens/widget?lang=en&catalog=5").Blocks[0].RingRow.Items[1]
	if minutes.ValueText != "42 min" || minutes.AsOf != yesterday || minutes.Caption == "" {
		t.Fatalf("widget exercise %+v", minutes)
	}
}
