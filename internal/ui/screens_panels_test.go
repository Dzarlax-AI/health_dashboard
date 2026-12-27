package ui

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	api "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func TestScreenSleepPanelsSameNight(t *testing.T) {
	const day = "2026-10-02"
	source := "ring"
	hours := 7.
	minutes, ref, score := 420, 450, 81
	b := &health.BriefingResponse{Date: day, Sleep: &health.SleepAnalysis{LatestDate: day, LatestTotal: &hours, Sources: []health.SleepSourceSummary{{Source: source, Total: hours}}}, SleepQuality: &health.SleepQualityBreakdown{ScorePct: &score, Confidence: health.SleepQualityConfidenceFinal}}
	c := &health.SleepDurationComparison{Status: health.SleepComparisonAvailable, Source: source, DurationMinutes: &minutes, ReferenceMinutes: &ref, WakeDate: day, RuleVersion: "test"}
	in := screens.SleepInput{Lang: "ru", Latest: &api.SleepNight{Date: day, AsleepHours: &hours, Source: &source}, Comparison: c}
	need := &insight.ResultSleepNeed{Hours: &hours, Basis: "goal"}
	for _, lang := range []string{"en", "ru", "sr"} {
		in.Lang = lang
		panels := presentSleepPanels(in, b, need)
		if len(panels) != 3 || panels[0].Key != "sleep_duration" || panels[1].Key != "sleep_score" || panels[2].Key != "sleep_need" {
			t.Fatal(lang, panels)
		}
		v := screens.BuildSleep(in)
		v.Catalog = 9
		v.Panels = panels
		if err := v.ValidateCatalog(9); err != nil {
			t.Fatal(err)
		}
		v.Catalog = 8
		if v.ValidateCatalog(8) == nil {
			t.Fatal("leak to v8")
		}
		v.Catalog = 9
		v.Panels[0].Date = "2026-10-01"
		if v.ValidateCatalog(9) == nil {
			t.Fatal("mixed dates")
		}
	}
	c.Source = "other"
	if len(presentSleepPanels(in, b, need)) != 1 {
		t.Fatal("mixed sources")
	}
	c.WakeDate = "2026-10-01"
	if len(presentSleepPanels(in, b, need)) != 0 {
		t.Fatal("wrong night")
	}
}
func TestScreenActivityAlignment(t *testing.T) {
	const day = "2026-11-01"
	in := screens.SectionInput{Lang: "ru", Page: api.SectionResponse{Key: "activity", Summary: "rolling", Details: []api.SectionDetail{{Label: "kcal"}}}, Quantities: map[string]api.MetricQuantityResponse{"step_count": {Points: []storage.MetricQuantityPoint{{Date: day, Qty: 200}}}}}
	c := &health.ActivityVsUsual{Date: day, Value: 200.00003, BaselineAvg: 400, BaselineDays: 12, PctOfUsual: 50}
	if activityPanels(&in, c, "", day) != nil {
		t.Fatal("compared partial and whole days")
	}
	if p := activityPanels(&in, c, "09", day); len(p) != 1 || !strings.Contains(p[0].Blocks[1].Text, "09:00") || in.Page.Summary != "" || in.Page.Details[1].Label != "kcal" {
		t.Fatal(p)
	}
	c.Value = 201
	if activityPanels(&in, c, "09", day) != nil {
		t.Fatal("mixed snapshots")
	}
}
func TestScreenCardioObservationDates(t *testing.T) {
	for _, lang := range []string{"en", "ru", "sr"} {
		in := screens.SectionInput{Lang: lang, Page: api.SectionResponse{Key: "cardio"}}
		m := api.ScreenView{Title: "VO₂", Params: map[string]string{"metric": "vo2_max"}, Blocks: []api.ScreenBlock{{MetricSeries: &api.ScreenMetricSeries{Kind: "points", Points: []api.ScreenMetricPoint{{Date: "2025-12-27", Value: 30, Text: "30"}}, Band: &api.ScreenMetricBand{Label: "range"}}}}}
		p := presentCardioPanels(&in, []api.ScreenView{m})
		if len(p) != 1 || p[0].Date != "2025-12-27" || !strings.Contains(p[0].Blocks[1].Items[0].Detail, "2025 · range") {
			t.Fatal(p)
		}
		in.Quantities = map[string]api.MetricQuantityResponse{"vo2_max": {Points: []storage.MetricQuantityPoint{{Date: "2026-01-01", Qty: 35}}}}
		if presentCardioPanels(&in, []api.ScreenView{m}) != nil {
			t.Fatal("mixed readings")
		}
	}
}
func TestScreenPanelNegotiation(t *testing.T) {
	f := screenReadsFixture(t)
	if err := f.db.SaveSettings(map[string]string{screenFlag("section"): "true", screenFlag("energy"): "true", screenSleepSetting: "true"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"section?section=cardio&", "section?section=activity&", "energy?", "sleep?"} {
		for _, version := range []string{"8", "9"} {
			raw := f.get(t, "/api/screens/"+path+"catalog="+version+"&lang=ru")
			var v api.ScreenView
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			if !v.Enabled || strconv.Itoa(v.Catalog) != version || v.ValidateCatalog(v.Catalog) != nil || version == "8" && v.Panels != nil {
				t.Fatal(path, version)
			}
			if path == "section?section=activity&" && version == "9" && len(v.Panels) == 0 {
				t.Fatal("the seeded same-hour comparison was not served")
			}
		}
	}
}
