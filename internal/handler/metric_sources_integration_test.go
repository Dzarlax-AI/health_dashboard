package handler

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/storage"
)

func TestParseMetricSourcesDropsOnlyBadEntries(t *testing.T) {
	long := strings.Repeat("x", 129)
	raw := `[{"source":"A\u00a0b ","source_bundle":" com.apple.health ","source_product_type":"Watch7,5"},
		{"source":"A\u00a0b ","source_bundle":"com.apple.health","source_product_type":"Watch7,5"},
		{"source":"Phone","source_product_type":"iPhone17,1"},
		{"source":"","source_bundle":"com.apple.health"}, {"source":"No fields"}, 7, {"source":5},
		{"source":"Bad","source_bundle":"` + long + `","source_product_type":"a\u0001b"}]`
	want := []storage.MetricSource{
		{Name: "A\u00a0b ", Bundle: "com.apple.health", ProductType: "Watch7,5"},
		{Name: "Phone", ProductType: "iPhone17,1"},
	}
	if got := parseMetricSources(json.RawMessage(raw)); !reflect.DeepEqual(got, want) {
		t.Fatalf("sources = %+v", got)
	}
	for _, bad := range []string{``, `null`, `{}`, `"x"`} {
		if got := parseMetricSources(json.RawMessage(bad)); got != nil {
			t.Errorf("%q parsed as %+v", bad, got)
		}
	}
	// A malformed list never costs the upload its points.
	points, err := parseMetricPoints([]byte(`{"data":{"metric_sources":{"a":1},"metrics":[{"name":"step_count","units":"count","data":[{"date":"2026-12-10 10:00:00 +0000","source":"P","qty":5}]}]}}`))
	if err != nil || len(points) != 1 {
		t.Fatalf("points = %v (%v)", points, err)
	}
}

// A renamed watch is "other" by name. Its reported product type makes it the
// day's step source before the iPhone, and recent days counted before the
// report are rebuilt.
func TestReportedWatchOutranksPhone(t *testing.T) {
	ctx, db, pool := historyFixture(t, "metric_sources")
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	settled := time.Now().UTC().AddDate(0, 0, -40).Format(time.DateOnly)
	upload := func(sources string) {
		t.Helper()
		body := fmt.Sprintf(`{"data":{%s"metrics":[{"name":"step_count","units":"count","data":[
			{"date":"%[2]s 10:00:00 +0000","source":"Running friend","qty":100},{"date":"%[2]s 10:00:00 +0000","source":"iPhone","qty":300},
			{"date":"%[3]s 10:00:00 +0000","source":"Running friend","qty":100},{"date":"%[3]s 10:00:00 +0000","source":"iPhone","qty":300}]}]}}`, sources, day, settled)
		id := insertReceipt(t, db, body, "")
		if _, dates, err := newHistoryHandler(&historyCalls{}).processAcceptedRecord(db, id, []byte(body), "", false); err != nil {
			t.Fatal(err)
		} else if err := db.UpsertRecentCache(dates, false); err != nil {
			t.Fatal(err)
		}
	}
	steps := func(date string) (value float64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT steps FROM daily_scores WHERE date=$1`, date).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	upload("")
	if got := steps(day); got != 300 {
		t.Fatalf("steps by name = %v, want the phone's 300", got)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM settings WHERE key='_cache_maintenance_v1'`); err != nil {
		t.Fatal(err)
	}
	source := []storage.MetricSource{{Name: "Running friend", Bundle: "com.apple.health", ProductType: "Watch7,5"}}
	if err := db.SaveMetricSources(ctx, source, time.Now()); err != nil {
		t.Fatal(err)
	}
	dirty, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, recent := dirty[day]; !recent || len(dirty) != 1 {
		t.Fatalf("dirty dates = %v, want only the unsettled %s", dirty, day)
	}
	upload(`"metric_sources":[{"source":"Running friend","source_bundle":"com.apple.health","source_product_type":"Watch7,5"}],`)
	if got := steps(day); got != 100 {
		t.Fatalf("steps by device = %v, want the watch's 100", got)
	}
	// Another model under the same name with another kind: the name decides again.
	source[0].ProductType = "iPhone17,1"
	if err := db.SaveMetricSources(ctx, source, time.Now()); err != nil {
		t.Fatal(err)
	}
	var rows, decided int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(device_kind) FROM metric_sources`).Scan(&rows, &decided); err != nil || rows != 2 || decided != 0 {
		t.Fatalf("rows=%d decided=%d (%v)", rows, decided, err)
	}
}
