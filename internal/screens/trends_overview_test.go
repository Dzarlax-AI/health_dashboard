package screens

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func ptr[T any](v T) *T { return &v }

func trendsOverviewSample() TrendsInput {
	in := trendsSample()
	in.Lang, in.Catalog, in.Overview = "ru", clientapi.ScreenCatalogV10, true
	in.History.Points = []health.ReadinessPoint{
		{Date: "2026-12-01", Score: 61}, {Date: "2026-12-05", Score: 64},
		{Date: "2026-12-06", Score: 70}, {Date: "2026-12-09", NoScore: true}, {Date: "2026-12-11", Score: 78},
	}
	in.Nights = []clientapi.SleepNight{
		{Date: "2026-12-04", AsleepHours: ptr(7.5)}, {Date: "2026-12-07", AsleepHours: ptr(6.25)},
		{Date: "2026-12-08"}, {Date: "2026-12-10", AsleepHours: ptr(6.5)},
	}
	in.Compare = []storage.TrendPeriodRow{
		{Metric: "readiness", CurFrom: "2026-12-04", CurTo: "2026-12-10", PrevFrom: "2026-11-27", PrevTo: "2026-12-03", Days: 7, Need: 4, CurDays: 6, PrevDays: 7,
			CurMean: ptr(71.5), PrevMean: ptr(63.0), Delta: ptr(8.5), Threshold: ptr(2.0), Status: "better", Rank: ptr(1)},
		{Metric: "sleep_duration", CurFrom: "2026-12-04", CurTo: "2026-12-10", PrevFrom: "2026-11-27", PrevTo: "2026-12-03", Days: 7, Need: 4, CurDays: 5, PrevDays: 6,
			CurMean: ptr(6.6), PrevMean: ptr(7.4), Delta: ptr(-0.8), Threshold: ptr(0.5), Status: "worse", Rank: ptr(2)},
		{Metric: "energy", CurFrom: "2026-12-04", CurTo: "2026-12-10", PrevFrom: "2026-11-27", PrevTo: "2026-12-03", Days: 7, Need: 4, CurDays: 7, PrevDays: 7,
			CurMean: ptr(41.4), PrevMean: ptr(42.0), Delta: ptr(-0.6), Threshold: ptr(3.1), Status: "stable"},
		{Metric: "steps", CurFrom: "2026-12-04", CurTo: "2026-12-10", PrevFrom: "2026-11-27", PrevTo: "2026-12-03", Days: 7, Need: 4, CurDays: 7, PrevDays: 7,
			CurMean: ptr(6120.4), PrevMean: ptr(8430.6), Delta: ptr(-2310.2), Threshold: ptr(1500.0), Status: "down", Rank: ptr(3)},
		{Metric: "exercise", CurFrom: "2026-12-04", CurTo: "2026-12-10", PrevFrom: "2026-11-27", PrevTo: "2026-12-03", Days: 7, Need: 4, CurDays: 3, PrevDays: 6,
			PrevMean: ptr(24.0), Status: "insufficient"},
	}
	return in
}

func encodeView(t *testing.T, v clientapi.ScreenView) []byte {
	t.Helper()
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestTrendsActivityRows(t *testing.T) {
	rows := BuildTrends(trendsOverviewSample()).Blocks[1].Comparison.Rows
	got := map[string]clientapi.ScreenComparisonRow{}
	for _, r := range rows {
		got[r.ID] = r
	}
	if e := got["energy"]; e.Label != "Энергия к концу дня" || e.ValueText != "41" || e.ChangeText != "−1" || e.Tone != "neutral" || e.Navigation.Screen != "energy" {
		t.Fatalf("energy: %+v", e)
	}
	if s := got["steps"]; s.ValueText != "6\u00a0120" || s.BaselineText != "8\u00a0431" || s.ChangeText != "−2\u00a0311" || s.Tone != "neutral" || s.Trend != "down" || s.Navigation.Metric != "step_count" {
		t.Fatalf("steps: %+v", s)
	}
	if x := got["exercise"]; x.ValueText != "" || x.StatusText != "Мало данных" || x.CoverageText != "3 из 7 дн." || x.Navigation.Metric != "apple_exercise_time" {
		t.Fatalf("exercise: %+v", x)
	}
}

func TestTrendsOverviewFixture(t *testing.T) {
	view := BuildTrends(trendsOverviewSample())
	if err := view.ValidateCatalog(clientapi.ScreenCatalogV10); err != nil {
		t.Fatal(err)
	}
	if view.ValidateCatalog(clientapi.ScreenCatalogV9) == nil {
		t.Fatal("a v10 overview passed catalog 9")
	}
	want := []string{"trends.headline", "trends.compare", "trends.readiness", "trends.history", "trends.sleep_history", "trends.sections"}
	if !slices.Equal(ids(view), want) {
		t.Fatalf("layout: %v", ids(view))
	}
	h := view.Blocks[0].Callout
	if h.Title != "Восстановление: выше, чем в предыдущие 7 дн." || h.Tone != "positive" || h.Navigation == nil || h.Navigation.Params["section"] != "recovery" ||
		h.Body != "В среднем 72 против 63 · 6 из 7 дн." {
		t.Fatalf("headline: %+v", h)
	}
	c := view.Blocks[1].Comparison
	if c.From != "2026-12-04" || c.To != "2026-12-10" || c.PeriodText != "4 декабря – 10 декабря" || len(c.Rows) != 5 {
		t.Fatalf("comparison: %+v", c)
	}
	if r := c.Rows[0]; r.ValueText != "72" || r.BaselineText != "63" || r.ChangeText != "+9" {
		t.Fatalf("readiness row: %+v", r)
	}
	if s := c.Rows[1]; s.ValueText != "6 ч 36 мин" || s.BaselineText != "7 ч 24 мин" || s.ChangeText != "−48 мин" || s.Tone != "warning" || s.Trend != "down" || s.Navigation.Screen != "sleep" {
		t.Fatalf("sleep row: %+v", s)
	}
	// The chart covers the last 7 days ending today; older points stay out.
	if ch := view.Blocks[3].ChartLine; len(ch.Points) != 3 || ch.CoverageText != "3 из 7 дн." {
		t.Fatalf("readiness chart: %+v", ch)
	}
	if ch := view.Blocks[4].ChartLine; len(ch.Points) != 2 || ch.Points[0].Date != "2026-12-07" || ch.CoverageText != "2 из 7 дн." {
		t.Fatalf("sleep chart: %+v", ch)
	}
	if view.Blocks[2].Stat.Caption != "" {
		t.Fatal("the overview keeps the start-of-range caption")
	}

	const path = "../api/testdata/screens/v10_trends_ru.json"
	got := encodeView(t, view)
	if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
		if err := os.WriteFile(path, got, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if fixture, err := os.ReadFile(path); err != nil || !bytes.Equal(fixture, got) {
		t.Fatalf("composed screen differs from %s: %v", path, err)
	}
}

func TestTrendsOverviewHeadlines(t *testing.T) {
	in := trendsOverviewSample()
	for i := range in.Compare {
		in.Compare[i].Status, in.Compare[i].Rank = "stable", nil
	}
	if h := BuildTrends(in).Blocks[0].Callout; h.Title != "Заметных изменений нет" || h.Tone != "neutral" || h.Navigation != nil {
		t.Fatalf("stable: %+v", h)
	}
	for i := range in.Compare {
		in.Compare[i].Status, in.Compare[i].Delta, in.Compare[i].CurMean, in.Compare[i].CurDays = "insufficient", nil, nil, 0
	}
	view := BuildTrends(in)
	if err := view.ValidateCatalog(clientapi.ScreenCatalogV10); err != nil {
		t.Fatal(err)
	}
	if h := view.Blocks[0].Callout; h.Title != "Пока мало данных для сравнения" || h.Body != "В каждом периоде нужно хотя бы 4 дн. с данными." {
		t.Fatalf("insufficient: %+v", h)
	}
	if r := view.Blocks[1].Comparison.Rows[0]; r.ValueText != "" || r.ChangeText != "" || r.Trend != "" || r.StatusText != "Мало данных" {
		t.Fatalf("insufficient row: %+v", r)
	}
	// No comparison rows and no history: only the sections remain.
	in.Compare, in.History.Points, in.Nights = nil, nil, nil
	if v := BuildTrends(in); !slices.Equal(ids(v), []string{"trends.sections"}) || v.ValidateCatalog(clientapi.ScreenCatalogV10) != nil {
		t.Fatalf("empty: %v", ids(v))
	}
}

// Released apps (catalogs 2-9) get the same overview in blocks they already
// render: no app update is needed to see it.
func TestTrendsOverviewForReleasedCatalogs(t *testing.T) {
	for _, catalog := range []int{clientapi.ScreenCatalogV2, clientapi.ScreenCatalogV5, clientapi.ScreenCatalogV9} {
		in := trendsOverviewSample()
		in.Catalog = catalog
		v := BuildTrends(in)
		if err := v.ValidateCatalog(catalog); err != nil {
			t.Fatalf("catalog %d: %v", catalog, err)
		}
		want := []string{"trends.headline", "trends.compare_period", "trends.compare", "trends.readiness", "trends.history", "trends.sleep_history", "trends.sections"}
		if v.Catalog != catalog || !slices.Equal(ids(v), want) {
			t.Fatalf("catalog %d layout: %v", catalog, ids(v))
		}
		rows := v.Blocks[2].List.Rows
		if rows[1].Title != "Длительность сна" || rows[1].ValueText != "6 ч 36 мин" || rows[1].Tone != "warning" ||
			rows[1].Subtitle != "Раньше 7 ч 24 мин · Изменение −48 мин · Хуже · 5 из 7 дн." || rows[1].Navigation == nil {
			t.Fatalf("catalog %d row: %+v", catalog, rows[1])
		}
		if c := v.Blocks[4].ChartLine; c.CoverageText != "" || c.Caption != "Последние 7 дней · 3 из 7 дн." {
			t.Fatalf("catalog %d chart: %+v", catalog, c)
		}
		if catalog != clientapi.ScreenCatalogV5 {
			continue
		}
		const path = "../api/testdata/screens/v5_trends_ru.json"
		got := encodeView(t, v)
		if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
			if err := os.WriteFile(path, got, 0644); err != nil {
				t.Fatal(err)
			}
		}
		if fixture, err := os.ReadFile(path); err != nil || !bytes.Equal(fixture, got) {
			t.Fatalf("composed screen differs from %s: %v", path, err)
		}
	}
	// An insufficient row keeps the status as its value.
	in := trendsOverviewSample()
	in.Catalog = clientapi.ScreenCatalogV5
	in.Compare[1].Status, in.Compare[1].Delta, in.Compare[1].CurMean, in.Compare[1].Rank = "insufficient", nil, nil, nil
	if r := BuildTrends(in).Blocks[2].List.Rows[1]; r.ValueText != "Мало данных" || r.Subtitle != "5 из 7 дн." {
		t.Fatalf("insufficient row: %+v", r)
	}
}

// Load and day stress rows are navigable to the energy screen; the labels are
// text keys (empty until the catalog texts exist), never a new block type.
func TestTrendsLoadAndDayStressNavigation(t *testing.T) {
	tx := newTexts(dbtmetrics.Presentation(), clientapi.ScreenKeyTrends, "en")
	for _, m := range []string{"load", "day_stress"} {
		n := comparisonNavigation(m, tx)
		if n == nil || n.Kind != clientapi.ScreenNavigationOpenScreen || n.Screen != "energy" {
			t.Fatalf("%s: %+v", m, n)
		}
	}
}

func TestFormatTrendValuePercent(t *testing.T) {
	m := dbtmetrics.TrendsMetric{Key: "load", Unit: "percent", Decimals: 0}
	if got := formatTrendValue(103.4, m, "ru"); got != "103 %" {
		t.Fatalf("value %q", got)
	}
	if got := formatTrendDelta(-4, m, "ru"); strings.Contains(got, "%") {
		t.Fatalf("delta is percentage points, got %q", got)
	}
}
