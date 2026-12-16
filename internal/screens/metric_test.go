package screens

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func metricFixture() MetricInput {
	start := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	in := MetricInput{Metric: "step_count", Hour: "18", Title: "Шаги", Lang: "ru", From: "2026-11-16", To: "2026-12-15", Days: 30, GeneratedAt: start.AddDate(0, 0, 29).Add(18 * time.Hour)}
	for i, v := range []float64{6540, 8074, 9900, 5120, 0, 6450, 9340, 10220, 7810, 5420, -1, 7800, 8520, 4490, 7100, 8600, 11320, 9870, 5610, 6950, 8260, 9040, 5210, 7850, 6400, -1, 10500, 7400, 8900, 9860} {
		if v >= 0 {
			in.Points = append(in.Points, storage.MetricQuantityPoint{Date: start.AddDate(0, 0, i).Format(time.DateOnly), Qty: v})
		}
	}
	in.Steps = &health.ActivityVsUsual{Value: 9860, BaselineAvg: 8620, BaselineDays: 24, PctOfUsual: 114, Date: in.To}
	return in
}

func TestMetricFixture(t *testing.T) {
	v := BuildMetric(metricFixture())
	if err := v.ValidateCatalog(6); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := "../api/testdata/screens/v6_steps_ru.json"
	if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
		if err := os.WriteFile(path, append(raw, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, bytes.TrimSpace(expected)) {
		t.Fatalf("metric fixture drift: %v", err)
	}
	for cat := 1; cat < 6; cat++ {
		v.Catalog = cat
		if v.ValidateCatalog(cat) == nil {
			t.Fatalf("accepted v6 screen as v%d", cat)
		}
	}
}
func TestMetricMissingAndSparse(t *testing.T) {
	in := metricFixture()
	in.Steps.Date = in.From
	v := BuildMetric(in)
	s := v.Blocks[0].MetricSeries
	if s.Reference != "" || len(v.Blocks) != 2 || v.Blocks[1].ID != "metric.about" || s.Points[4].Value != 0 || len(s.Points) != 28 {
		t.Fatal("stale reference, lost zero or invented point")
	}
	in.Points = nil
	if v := BuildMetric(in); v.Enabled || v.Blocks == nil {
		t.Fatal("missing data should fall back")
	}
}
func TestMetricVariants(t *testing.T) {
	for _, lang := range []string{"ru", "en", "sr"} {
		for metric, kind := range map[string]string{"night_heart_rate": "line", "resting_heart_rate": "line", "step_count": "bar", "six_min_walk_distance": "points", "six_minute_walking_test_distance": "points"} {
			in := metricFixture()
			in.Lang = lang
			in.Metric = metric
			in.Points = in.Points[len(in.Points)-1:]
			v := BuildMetric(in)
			if err := v.ValidateCatalog(6); err != nil || v.Blocks[0].MetricSeries.Kind != kind {
				t.Fatalf("%s %s: %v", metric, lang, err)
			}
			raw, _ := json.Marshal(v)
			if strings.Contains(string(raw), "{value}") || strings.Contains(string(raw), "{days}") {
				t.Fatal("unresolved placeholder")
			}
		}
	}
}

func TestMetricReferenceRequiresFreshComparableData(t *testing.T) {
	in := metricFixture()
	in.Hour = ""
	if BuildMetric(in).Blocks[0].MetricSeries.Reference != "" {
		t.Fatal("no cutoff for today's comparison")
	}
	in.Metric = "night_heart_rate"
	in.Night = &health.NightBaseline{N: 9, Mean: 55}
	if BuildMetric(in).Blocks[0].MetricSeries.Reference != "" {
		t.Fatal("stale night comparison")
	}
	in.Night.Fresh = 9
	if BuildMetric(in).Blocks[0].MetricSeries.Reference == "" {
		t.Fatal("missing night comparison")
	}
}

func TestWindowPresentation(t *testing.T) {
	in := metricFixture()
	lo, hi, now, before, pairs := 65., 68., 67., 66., 6
	in.Window = &storage.MetricWindow{Low: &lo, High: &hi, Recent: &now, Previous: &before, Pairs: &pairs}
	in.Metric = "resting_heart_rate"
	for _, lang := range []string{"en", "sr", "ru"} {
		in.Lang = lang
		v := BuildMetric(in)
		s := v.Blocks[0].MetricSeries
		if err := v.ValidateCatalog(6); err != nil || s.Band == nil || !strings.Contains(s.Band.Label, "65–68") || !strings.Contains(s.Trend, "67") || strings.Contains(s.Trend, "{") {
			t.Fatalf("bad window %+v %v", s, err)
		}
		s.Band.Low = s.Band.High
		if v.ValidateCatalog(6) == nil {
			t.Fatal("empty band accepted")
		}
	}
	hi = lo
	if BuildMetric(in).Blocks[0].MetricSeries.Band != nil {
		t.Fatal("degenerate range")
	}
	in.Metric = "six_min_walk_distance"
	if BuildMetric(in).Blocks[0].MetricSeries.Trend != "" {
		t.Fatal("sparse test trend")
	}
}
