package screens

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"testing"

	api "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func TestSectionComposedFixture(t *testing.T) {
	in := SectionInput{GeneratedAt: now, Days: 7, Lang: "ru",
		Page: api.SectionResponse{Key: "recovery", Title: "Восстановление", Summary: "Пульс в покое в привычном диапазоне.",
			Details: []api.SectionDetail{
				{Label: "ВСР", Value: "47 ms", Trend: "up", AsOf: "2026-12-09"},
				{Label: "Пульс в покое", Value: "58 bpm", Trend: "stable", AsOf: "2026-12-11"},
			},
			Charts: []api.SectionChart{
				{Metric: "heart_rate_variability", Type: "line", Label: "ВСР", Unit: "ms", ColorToken: "heart"},
				{Metric: "resting_heart_rate", Type: "line", Label: "Пульс в покое", Unit: "bpm", ColorToken: "heart"},
				{Virtual: true, Label: "Восстановление", ColorToken: "readiness"},
			},
			Explains: []api.SectionExplain{{Title: "Пульс в покое", Body: "Сравниваем с обычным уровнем."}}},
		Briefing:  &health.BriefingResponse{Date: "2026-12-11", ReadinessLatest: &health.DatedValue{Value: 78, Date: "2026-12-09"}},
		Readiness: api.ReadinessHistoryResponse{Points: []health.ReadinessPoint{{Date: "2026-12-09", Score: 78}}},
		Quantities: map[string]api.MetricQuantityResponse{
			"heart_rate_variability": {Points: []storage.MetricQuantityPoint{{Date: "2026-12-09", Qty: 47}}},
			"resting_heart_rate":     {Points: []storage.MetricQuantityPoint{{Date: "2026-12-09", Qty: 61}, {Date: "2026-12-11", Qty: 58}}},
		},
	}
	view := BuildSection(in)
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if view.Hero.AsOf != "2026-12-09" || view.Hero.Ring.ValueText != "78" {
		t.Fatal(view.Hero)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(view); err != nil {
		t.Fatal(err)
	}
	const file = "../api/testdata/screens/v2_section_composed.json"
	if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
		if err := os.WriteFile(file, buf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, buf.Bytes()) {
		t.Fatal("section screen differs from fixture")
	}
}

func TestSectionDetailOrderAndGaps(t *testing.T) {
	in := SectionInput{Lang: "sr", Days: 90, GeneratedAt: now, Page: api.SectionResponse{Key: "sleep", Title: "San", Summary: "Pregled sna",
		Details: []api.SectionDetail{{Label: "A", Value: "7.4 h", AsOf: "2026-12-09"}, {Label: "B", Value: "14%"}, {Label: "C", Value: "18%"}, {Label: "D", Value: "±0.5h"}},
		Charts:  []api.SectionChart{{Stacked: true, Label: "San"}}},
		Nights: []api.SleepNight{{Date: "2026-12-09", UnspecifiedHours: f(7.4)}, {Date: "2026-12-11", DeepHours: f(0), CoreHours: f(5.5)}}}
	view := BuildSection(in)
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if view.Hero.Ring.ValueText != "7,4 h" || view.Hero.Ring.Fraction != nil || view.Date != "2026-12-11" {
		t.Fatal(view.Hero)
	}
	var ids []string
	for _, b := range view.Blocks {
		ids = append(ids, b.ID)
	}
	if !reflect.DeepEqual(ids, []string{"section.kpis", "section.overview", "section.details.0", "section.chart.sleep_stages"}) {
		t.Fatal(ids)
	}
	if got := view.Blocks[0].ValueCards.Items; len(got) != 2 || got[0].Title != "B" || got[1].Title != "C" {
		t.Fatal(got)
	}
	if got := view.Blocks[2].ValueCards.Items[0]; got.Title != "D" || got.ValueText != "±0,5h" {
		t.Fatal(got)
	}
	pts := view.Blocks[3].ChartStacked.Points
	if len(pts) != 2 || len(pts[0].Values) != 1 || !reflect.DeepEqual(pts[1].Values, map[string]float64{"deep": 0, "core": 5.5}) {
		t.Fatal(pts)
	}
}

func TestSectionPartialDataObservationDate(t *testing.T) {
	const older = "2026-12-08"
	const latest = "2026-12-09"
	const later = "2026-12-10"
	for _, tc := range []struct {
		input    SectionInput
		heroDate string
	}{
		{SectionInput{Page: api.SectionResponse{Key: "activity", Title: "Activity",
			Details: []api.SectionDetail{{Label: "Steps", Value: "4,200"}},
			Charts:  []api.SectionChart{{Metric: "step_count", Label: "Steps", Type: "bar", ColorToken: "activity"}}},
			Quantities: map[string]api.MetricQuantityResponse{"step_count": {Points: []storage.MetricQuantityPoint{{Date: latest, Qty: 4200}}}}}, ""},
		{SectionInput{Page: api.SectionResponse{Key: "cardio", Title: "Cardio",
			Details: []api.SectionDetail{{Label: "Blood oxygen", Value: "98%", AsOf: older}, {Label: "Respiratory rate", Value: "15 br/min", AsOf: latest}}}}, older},
		{SectionInput{Page: api.SectionResponse{Key: "recovery", Title: "Recovery",
			Charts: []api.SectionChart{{Virtual: true, Label: "Recovery", ColorToken: "readiness"}}},
			Briefing:  &health.BriefingResponse{ReadinessLatest: &health.DatedValue{Value: 72, Date: older}},
			Readiness: api.ReadinessHistoryResponse{Points: []health.ReadinessPoint{{Date: latest, Score: 74}, {Date: later, NoScore: true}}}}, older},
		{SectionInput{Page: api.SectionResponse{Key: "sleep", Title: "Sleep", Charts: []api.SectionChart{{Stacked: true, Label: "Sleep stages"}}},
			Nights: []api.SleepNight{{Date: latest, CoreHours: f(4.5)}, {Date: later}}}, ""},
	} {
		for _, days := range []int{7, 30, 90} {
			t.Run(tc.input.Page.Key+"/"+strconv.Itoa(days), func(t *testing.T) {
				in := tc.input
				in.GeneratedAt, in.Lang, in.Days = now, "en", days
				view := BuildSection(in)
				if err := view.ValidateCatalog(2); err != nil {
					t.Fatal(err)
				}
				if view.Date != latest {
					t.Fatalf("observation date = %q, want %q", view.Date, latest)
				}
				if in.Page.Key != "sleep" && (view.Hero == nil || view.Hero.AsOf != tc.heroDate) {
					t.Fatalf("hero = %+v, want as_of %q", view.Hero, tc.heroDate)
				}
			})
		}
	}
}

func TestSectionWithoutObservations(t *testing.T) {
	for _, key := range []string{"activity", "cardio", "recovery", "sleep"} {
		t.Run(key, func(t *testing.T) {
			in := SectionInput{GeneratedAt: now, Days: 7, Lang: "en", Page: api.SectionResponse{
				Key: key, Title: key, Summary: "No recent data", Explains: []api.SectionExplain{{Title: "About", Body: "How this is measured."}}},
				Briefing: &health.BriefingResponse{Date: "2026-12-11"}}
			view := BuildSection(in)
			if err := view.ValidateCatalog(2); err != nil {
				t.Fatal(err)
			}
			if view.Date != "" || view.Hero != nil || len(view.Blocks) != 0 {
				t.Fatalf("expected an empty section, got %+v", view)
			}
		})
	}
}
