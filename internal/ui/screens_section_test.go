package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	api "health-receiver/internal/api"
)

func TestSectionScreenParams(t *testing.T) {
	for _, test := range []struct{ query, key, days string }{{"", "recovery", "30"}, {"section=other&days=14&metric=bad", "recovery", "30"}, {"section=cardio&days=90", "cardio", "90"}, {"section=sleep&days=7", "sleep", "7"}, {"section=activity&days=no", "activity", "30"}} {
		q, err := url.ParseQuery(test.query)
		if err != nil {
			t.Fatal(err)
		}
		if got := sectionScreenParams(q); !reflect.DeepEqual(got, map[string]string{"section": test.key, "days": test.days}) {
			t.Fatal(got)
		}
	}
}

func TestSectionScreenRoute(t *testing.T) {
	f := screenReadsFixture(t)
	const route = "/api/screens/section?lang=en&section=activity&days=7&catalog="
	get := func(catalog string) api.ScreenView {
		t.Helper()
		var view api.ScreenView
		if err := json.Unmarshal(f.get(t, route+catalog), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if get("2").Enabled {
		t.Fatal("flag off")
	}
	if err := f.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeySection): "true"}); err != nil {
		t.Fatal(err)
	}
	if get("1").Enabled {
		t.Fatal("catalog 1 enabled")
	}
	view := get("2")
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || view.Range == nil || view.Range.Selected != 7 || view.Params["section"] != "activity" {
		t.Fatal(view)
	}
	var charts []string
	var steps []api.ScreenValuePoint
	for _, b := range view.Blocks {
		if b.ChartBar != nil {
			charts = append(charts, b.ID)
			if b.ID == "section.chart.step_count" {
				steps = b.ChartBar.Points
			}
		}
	}
	if !reflect.DeepEqual(charts, []string{"section.chart.step_count", "section.chart.active_energy", "section.chart.apple_exercise_time"}) {
		t.Fatal(charts)
	}
	t.Setenv("HEALTH_METRICS_V1_ENABLED", "0")
	var quantities api.MetricQuantityResponse
	if err := json.Unmarshal(f.get(t, "/api/metrics/data?metric=step_count&days=7&view=quantity&bucket=day&agg=SUM"), &quantities); err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 || len(steps) != len(quantities.Points) {
		t.Fatal("step count does not match quantity route")
	}
	for i, p := range quantities.Points {
		v, ok := steps[i].Values["step_count"]
		if !ok || p.Qty != v || p.Date != steps[i].Date {
			t.Fatal(steps[i], p)
		}
	}
	for _, key := range []string{"recovery", "sleep", "cardio"} {
		var screen api.ScreenView
		if err := json.Unmarshal(f.get(t, "/api/screens/section?lang=en&days=7&catalog=2&section="+key), &screen); err != nil {
			t.Fatal(err)
		}
		if err := screen.ValidateCatalog(2); err != nil {
			t.Fatal(err)
		}
		if !screen.Enabled {
			t.Fatalf("%s is disabled", key)
		}
		for _, chart := range screen.Blocks {
			switch chart.ID {
			case "section.chart.readiness":
				var history api.ReadinessHistoryResponse
				if err := json.Unmarshal(f.get(t, "/api/readiness-history?days=7"), &history); err != nil {
					t.Fatal(err)
				}
				pts := chart.ChartLine.Points
				if len(pts) != len(history.Points) {
					t.Fatalf("readiness points: %d, route %d", len(pts), len(history.Points))
				}
				for i, p := range history.Points {
					score, present := pts[i].Values["readiness"]
					if pts[i].Date != p.Date || !present || score != float64(p.Score) {
						t.Fatal(pts[i], p)
					}
				}
			case "section.chart.sleep_stages":
				var nights api.SleepNightsResponse
				if err := json.Unmarshal(f.get(t, "/api/sleep/nights?days=7"), &nights); err != nil {
					t.Fatal(err)
				}
				want := map[string]map[string]float64{}
				for _, n := range nights.Nights {
					values := map[string]float64{}
					for stage, hours := range map[string]*float64{"deep": n.DeepHours, "core": n.CoreHours, "rem": n.REMHours, "awake": n.AwakeHours, "unspecified": n.UnspecifiedHours} {
						if hours != nil && (stage != "unspecified" || *hours > 0) {
							values[stage] = *hours
						}
					}
					if len(values) > 0 {
						want[n.Date] = values
					}
				}
				got := map[string]map[string]float64{}
				for _, p := range chart.ChartStacked.Points {
					got[p.Date] = p.Values
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatal("sleep chart differs from nights route")
				}
			}
		}
	}
	if _, err := f.admin.Exec(t.Context(), `ALTER TABLE hourly_metrics RENAME TO hourly_metrics_gone`); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, route+"2", nil)
	r.Header.Set("X-API-Key", "screen-reads")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("required read failure: %d", w.Code)
	}
}

func TestSectionChartAggregationsMatchQuantityContract(t *testing.T) {
	for _, key := range api.ScreenNavigationTargets[api.ScreenKeySection].Params["section"] {
		charts := sectionCharts(key, "en")
		if len(charts) == 0 {
			t.Fatalf("section %s has no charts", key)
		}
		for _, chart := range charts {
			if chart.Virtual || chart.Stacked {
				continue
			}
			agg, ok := resolveQuantityAggregation(chart.Metric, chart.Agg, false)
			if !ok || agg != chart.Agg {
				t.Errorf("%s: quantity reader rejects %s for %s", key, chart.Agg, chart.Metric)
			}
		}
	}
}
