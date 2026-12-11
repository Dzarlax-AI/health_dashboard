package screens

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"testing"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
)

func trendsSample() TrendsInput {
	return TrendsInput{Lang: "en", Days: 7, GeneratedAt: now,
		Briefing: &health.BriefingResponse{Today: "2026-12-11", Date: "2026-12-11", ReadinessTodayBand: "good", ReadinessTodayLabel: "Good"},
		History: clientapi.ReadinessHistoryResponse{
			Points: []health.ReadinessPoint{
				{Date: "2026-12-06", Score: 70},
				{Date: "2026-12-10", NoScore: true},
				{Date: "2026-12-11", Score: 78},
			},
			Change: &clientapi.ReadinessChange{FromDate: "2026-12-06", ToDate: "2026-12-11", FromScore: 70, ToScore: 78, Delta: 8},
		},
		Sections: []clientapi.SectionCatalogueEntry{
			{Key: "cardio", Icon: "heart", Title: "Cardio", Subtitle: "RHR · HRV · VO2 · respiratory"},
			{Key: "activity", Icon: "activity", Title: "Activity", Subtitle: "Steps · energy · exercise · distance"},
			{Key: "recovery", Icon: "leaf", Title: "Recovery", Subtitle: "Sleep summary · HRV CV · wrist temp"},
		},
	}
}

func TestTrendsComposedFixture(t *testing.T) {
	view := BuildTrends(trendsSample())
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if view.Hero != nil || !slices.Equal(ids(view), []string{"trends.readiness", "trends.history", "trends.sections"}) {
		t.Fatalf("layout: %v", ids(view))
	}
	stat := view.Blocks[0].Stat
	if stat.ValueText != "78" || stat.Caption != "8 points higher than the start of this range" || stat.Badge == nil || stat.Badge.Tone != "positive" {
		t.Fatalf("stat: %+v", stat)
	}
	chart := view.Blocks[1].ChartLine
	if len(chart.Points) != 2 || chart.Points[0].Date != "2026-12-06" || chart.Points[1].Date != "2026-12-11" {
		t.Fatalf("points: %+v", chart.Points)
	}
	const path = "../api/testdata/screens/v2_trends_composed.json"
	var got bytes.Buffer
	e := json.NewEncoder(&got)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(view); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
		if err := os.WriteFile(path, got.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, got.Bytes()) {
		t.Fatalf("composed screen differs from %s", path)
	}
}

func TestTrendsLatestAndEmpty(t *testing.T) {
	in := trendsSample()
	in.Sections = append(in.Sections, clientapi.SectionCatalogueEntry{Key: "unknown", Title: "Future section"})
	in.History = clientapi.ReadinessHistoryResponse{Points: []health.ReadinessPoint{{Date: "2026-12-06", Score: 0}, {Date: "2026-12-11", NoScore: true}}}
	view := BuildTrends(in)
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	stat := view.Blocks[0].Stat
	if stat.Label != "Latest value" || stat.AsOf != "2026-12-06" || stat.ValueText != "0" || stat.Badge != nil || stat.Caption != "No trend yet" {
		t.Fatalf("latest: %+v", stat)
	}
	in.History.Points = nil
	view = BuildTrends(in)
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(view), []string{"trends.sections"}) || len(view.Blocks[0].List.Rows) != 3 {
		t.Fatalf("empty: %+v", view)
	}
}

func TestTrendsComparison(t *testing.T) {
	for _, tc := range []struct {
		lang  string
		delta int
		want  string
	}{
		{"en", 0, "Unchanged from the start of this range"}, {"en", -1, "1 point lower than the start of this range"},
		{"ru", 21, "На 21 пункт выше, чем в начале периода"}, {"ru", -3, "На 3 пункта ниже, чем в начале периода"},
		{"sr", -11, "Za 11 poena niže nego na početku perioda"}} {
		in := trendsSample()
		in.Lang = tc.lang
		in.History.Change.Delta = tc.delta
		if got := BuildTrends(in).Blocks[0].Stat.Caption; got != tc.want {
			t.Errorf("%s %d: %s", tc.lang, tc.delta, got)
		}
	}
	in := trendsSample()
	in.History.Change = nil
	if got := BuildTrends(in).Blocks[0].Stat.Caption; got != "" {
		t.Errorf("unexpected comparison: %s", got)
	}
}
