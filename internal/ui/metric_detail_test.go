package ui

import (
	"encoding/json"
	"fmt"
	dbt "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
	"strings"
	"testing"
	"time"
)

func TestMetricDetailCoverage(t *testing.T) {
	c := dbt.Presentation()
	for alias, key := range dbt.HealthKitAliases() {
		if entry, ok := c.Resolve(alias); !ok || entry.Detail == nil {
			t.Errorf("missing policy %s -> %s", alias, key)
		}
	}
	for _, key := range c.IDs() {
		e, _ := c.Entry(key)
		if e.Kind != "metric" && key != "sleep_unspecified" {
			continue
		}
		p := e.Detail
		if p == nil || p.Unit == "" || p.Threshold <= 0 || !(p.Mode == "daily" || p.Mode == "regular" || p.Mode == "sparse" || p.Mode == "logged" || p.Mode == "dates") {
			t.Errorf("invalid policy %s", key)
			continue
		}
		for _, lang := range dbt.PresentationLanguages {
			if e.Plain.For(lang) == "" {
				t.Errorf("missing explanation %s", key)
			}
			item := storage.MetricSummary{Name: key, Units: p.Unit, UnitStatus: storage.MetricUnitKnown}
			in := screens.MetricDetail{MetricInput: screens.MetricInput{Metric: key, Lang: lang, Title: metricDisplayName(lang, key), Days: 7, From: "2026-10-01", To: "2026-10-07", GeneratedAt: time.Now(), Points: []storage.MetricQuantityPoint{{Date: "2026-10-06", Qty: 0}}}, Policy: detailPolicy(item)}
			if p.Signed {
				in.Points[0].Qty = -0.12
			}
			v := screens.BuildMetricDetail(in)
			if err := v.ValidateCatalog(7); err != nil || !v.Enabled {
				t.Errorf("%s/%s %v", key, lang, err)
				continue
			}
			if v.ValidateCatalog(6) == nil {
				t.Errorf("%s leaked to v6", key)
			}
			s := v.Blocks[0].MetricSeries
			if s.Kind != p.Kind || len(s.Points) != 1 || strings.Contains(s.Points[0].Text, "{") {
				t.Errorf("invalid %s point", key)
			}
			in.Points = nil
			in.LastAvailable = "2026-09-10"
			if err := screens.BuildMetricDetail(in).ValidateCatalog(7); err != nil {
				t.Errorf("%s empty period: %v", key, err)
			}
		}
	}
	for _, m := range []storage.MetricSummary{{Name: "custom"}, {Name: "body_mass", Units: "lb", UnitStatus: storage.MetricUnitKnown}, {Name: "body_mass", Units: "kg", UnitStatus: storage.MetricUnitMixed}} {
		if p := detailPolicy(m); p.Kind != "records" || p.Mode != "none" {
			t.Fatal("unsafe unit handling", m)
		}
	}
}

func TestMetricDetailCohorts(t *testing.T) {
	pts := []storage.MetricQuantityPoint{{Date: "a", Qty: 1}, {Date: "b", Qty: 0}}
	src := []storage.SourceDataPoints{{Source: "phone", Points: []storage.DataPoint{{Date: "a", Qty: 1}}}, {Source: "ring", Points: []storage.DataPoint{{Date: "b", Qty: 0}}}}
	if n := len(detailCohort(pts, src, nil)); n != 1 {
		t.Fatalf("source transition %d", n)
	}
	if len(detailCohort(pts, src, map[string]storage.SleepNightSource{"b": {Source: "phone"}})) != 0 {
		t.Fatal("wrong sleep source")
	}
	src[0].Points = append(src[0].Points, src[1].Points...)
	if len(detailCohort(pts, src, nil)) != 0 {
		t.Fatal("ambiguous source")
	}
}

func TestMetricDetailNegotiation(t *testing.T) {
	f := screenReadsFixture(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(f.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyMetric): "true"}))
	id, err := f.db.InsertRaw(storage.Record{ContentType: "application/json; metrics-contract=2", Payload: "{}"})
	check(err)
	now := time.Now().UTC()
	for _, v := range []struct {
		key, unit string
		age       int
		value     float64
	}{
		{"walking_speed", "m/s", 1, 1.5}, {"walking_speed", "m/s", 2, 1}, {"body_mass", "kg", 38, 72}, {"mood_valence", "valence", 1, -0.3}, {"symptom_acne", "ordinal", 1, 0},
	} {
		day := now.AddDate(0, 0, -v.age).Format(time.DateOnly)
		check(f.db.InsertPoints(id, []storage.MetricPoint{{MetricName: v.key, Units: v.unit, Date: day + " 08:00:00 +0000", Source: "Fixture", Qty: v.value}}))
		_, err := f.admin.Exec(t.Context(), `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val) VALUES($1,$2,'Fixture',$3,1,$3,$3)`, v.key, day+" 08:00", v.value)
		check(err)
	}
	check(f.db.PrepareMetricCatalog(t.Context()))
	read := func(key string, version, days int) api.ScreenView {
		t.Helper()
		var v api.ScreenView
		check(json.Unmarshal(f.get(t, fmt.Sprintf("/api/screens/metric?metric=%s&days=%d&lang=ru&catalog=%d", key, days, version)), &v))
		check(v.ValidateCatalog(version))
		return v
	}
	for n := 1; n <= 6; n++ {
		if read("walking_speed", n, 30).Enabled {
			t.Fatalf("legacy %d", n)
		}
	}
	for _, days := range []int{7, 30, 90} {
		start := time.Now()
		v := read("walking_speed", 7, days)
		if !v.Enabled || v.Blocks[0].MetricSeries.Trend == "" {
			t.Fatalf("expected daily fact %+v", v)
		}
		t.Logf("%d days: %s", days, time.Since(start))
		v = read("body_mass", 7, days)
		if !v.Enabled || (v.Blocks[0].MetricSeries.LastAvailable != "") != (days < 38) {
			t.Fatalf("invalid sparse %+v", v)
		}
	}
	for _, key := range []string{"mood_valence", "symptom_acne", "step_count"} {
		v := read(key, 7, 30)
		if !v.Enabled {
			t.Errorf("disabled %s", key)
			continue
		}
		s := v.Blocks[0].MetricSeries
		if key == "mood_valence" && (!s.Signed || s.Points[0].Value >= 0) || key == "symptom_acne" && s.Kind != "records" {
			t.Errorf("bad series %+v", s)
		}
	}
	for _, version := range []int{6, 7} {
		start := time.Now()
		for i := 0; i < 5; i++ {
			v := read("step_count", version, 30)
			if !v.Enabled || v.Catalog != version {
				t.Fatalf("step catalog %d unavailable", version)
			}
		}
		t.Logf("local steps v%d mean over 5 reads %s", version, time.Since(start)/5)
	}
	check(f.db.SaveSettings(map[string]string{metricV7Disabled: "true"}))
	if read("walking_speed", 7, 30).Enabled || !read("step_count", 6, 30).Enabled {
		t.Fatal("v7 rollback affected v6")
	}
}
