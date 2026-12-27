package ui

import (
	"encoding/json"
	"health-receiver/internal/storage"
	"strings"
	"testing"
	"time"

	api "health-receiver/internal/api"
)

func TestMetricScreenContractRoute(t *testing.T) {
	f := screenReadsFixture(t)
	const path = "/api/screens/metric?lang=ru&metric="
	get := func(suffix string) api.ScreenView {
		t.Helper()
		var v api.ScreenView
		if err := json.Unmarshal(f.get(t, path+suffix), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if get("step_count&catalog=6").Enabled {
		t.Fatal("opt-in required")
	}
	if err := f.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyMetric): "true"}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	day := f.db.TodayContext(ctx)
	id, err := f.db.InsertRaw(storage.Record{ContentType: "application/json; metrics-contract=2", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	const walk = "six_minute_walking_test_distance"
	if err := f.db.InsertPoints(id, []storage.MetricPoint{{MetricName: walk, Units: "m", Date: day + " 08:00:00 +0000", Source: "Fixture", Qty: 513}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.admin.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val) VALUES($1,$2,'Fixture',513,1,513,513)`, walk, day+" 08:00"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.PrepareMetricCatalog(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"step_count", "step_count&catalog=5", "unknown&catalog=6", "&catalog=6"} {
		v := get(suffix)
		if v.Enabled || v.Catalog != 0 || v.Blocks == nil || len(v.Blocks) > 0 {
			t.Fatalf("expected disabled for %s", suffix)
		}
	}
	for _, days := range []string{"7", "30", "90"} {
		v := get("step_count&catalog=6&days=" + days)
		if err := v.ValidateCatalog(6); err != nil || !v.Enabled || v.Params["days"] != days {
			t.Fatalf("invalid screen for %s days: %+v %v", days, v, err)
		}
		series := v.Blocks[0].MetricSeries
		if series.Band == nil || series.Trend == "" || series.Band.Low != 6775 || series.Band.High != 8125 {
			t.Fatalf("expected same four-week range for %s days: %+v %q", days, series.Band, series.Trend)
		}
		var raw api.MetricQuantityResponse
		if err := json.Unmarshal(f.get(t, "/api/metrics/data?view=quantity&bucket=day&metric=step_count&from="+series.From+"&to="+series.To), &raw); err != nil {
			t.Fatal(err)
		}
		if len(raw.Points) != len(series.Points) {
			t.Fatalf("length mismatch %d/%d", len(raw.Points), len(series.Points))
		}
		for i, p := range raw.Points {
			if p.Date != series.Points[i].Date || p.Qty != series.Points[i].Value {
				t.Fatalf("day %d mismatch", i)
			}
		}
	}

	rare := get(walk + "&catalog=6")
	if !rare.Enabled || rare.Date != day || len(rare.Blocks[0].MetricSeries.Points) != 1 || rare.Blocks[0].MetricSeries.Points[0].Text != "513 м" {
		t.Fatalf("rare value unavailable %+v", rare)
	}
	night := get("night_heart_rate&catalog=6&days=7")
	if !night.Enabled || night.Title != "Пульс во сне" || night.Blocks[0].MetricSeries.Reference == "" || night.Blocks[0].MetricSeries.Kind != "line" {
		t.Fatalf("night heart rate missing or no comparison %+v", night)
	}
	other := screenReadsFixture(t)
	var off api.ScreenView
	if err := json.Unmarshal(other.get(t, path+"step_count&catalog=6"), &off); err != nil || off.Enabled {
		t.Fatal("pilot enabled for another profile", err)
	}
}

func TestMetricScreenPairedContext(t *testing.T) {
	f := screenReadsFixture(t)
	ctx := t.Context()
	if err := f.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyMetric): "true"}); err != nil {
		t.Fatal(err)
	}
	today, err := time.Parse(time.DateOnly, f.db.TodayContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	day := func(age int) string { return today.AddDate(0, 0, -age).Format(time.DateOnly) }
	id, err := f.db.InsertRaw(storage.Record{ContentType: "application/json; metrics-contract=2", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.InsertPoints(id, []storage.MetricPoint{{MetricName: "step_count", Units: "count", Date: day(1) + " 13:00:00 +0000", Qty: 4000, Source: "Apple Watch"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.admin.Exec(ctx, `INSERT INTO grid_daily_readiness(date,raw_score,display_score,status,confidence,cap_reason,receipt,formula_version,rule_version,provisional,computed_at)
		SELECT d,s,s,'ok','high','','{}',9,1,false,now() FROM (VALUES($1::text,51),($2::text,78)) v(d,s) ON CONFLICT(date) DO UPDATE SET display_score=excluded.display_score`, day(1), day(8)); err != nil {
		t.Fatal(err)
	}
	if err := f.db.PrepareMetricCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	const path = "/api/screens/metric?catalog=6&days=7&metric=step_count&lang="
	for _, lang := range []string{"ru", "en", "sr"} {
		var v api.ScreenView
		if err := json.Unmarshal(f.get(t, path+lang), &v); err != nil {
			t.Fatal(err)
		}
		s := v.Blocks[0].MetricSeries
		if len(s.Points) != 7 || strings.Contains(s.Trend, "{") || !strings.Contains(s.Trend, "51") || !strings.Contains(s.Trend, "78") {
			t.Fatalf("%s: %s", lang, s.Trend)
		}
	}
}
