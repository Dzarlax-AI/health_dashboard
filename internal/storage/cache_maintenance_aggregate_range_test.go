package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// This file is the parity oracle of the set-based aggregate unit: the per-date
// path (rebuildHistoricalAggregateDate, one date per unit) stays callable and
// every scenario is run through both paths on the same synthetic multi-year
// corpus and pre-existing cache state.

const aggFixtureFrom, aggFixtureTo = "2022-10-01", "2024-03-31"

type aggFixtureRow struct {
	metric, unit, date, source, quality, origin string
	qty                                         float64
	receipt                                     int
}

func aggDay(d time.Time, h, m, s int, off string) string {
	return fmt.Sprintf("%s %02d:%02d:%02d %s", d.Format(isoDate), h, m, s, off)
}

// seedAggregateParityCorpus writes ~18 months (three calendar years) of source
// points and the pre-existing cache state a historical rebuild meets.
// It returns the dates carrying a pending HRV repair marker.
func seedAggregateParityCorpus(t *testing.T, db *DB) (hrvMarked []string) {
	t.Helper()
	ctx := context.Background()
	recLive := insertTestRawRecord(t, db, "agg-live")
	var recSum, recXML int64
	for _, r := range []struct {
		dst  *int64
		kind string
	}{{&recSum, "application/json; metrics-contract=2"}, {&recXML, "apple-health-import"}} {
		id, err := db.InsertRaw(Record{AutomationName: "agg-" + r.kind, ContentType: r.kind, Payload: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		*r.dst = id
	}
	rec := func(i int) int {
		if i%4 == 0 {
			return int(recSum)
		}
		return int(recLive)
	}

	start, _ := time.Parse(isoDate, aggFixtureFrom)
	end, _ := time.Parse(isoDate, aggFixtureTo)
	var rows []aggFixtureRow
	state := uint64(11)
	rnd := func() float64 {
		state = state*6364136223846793005 + 1442695040888963407
		return float64(state>>11) / float64(1<<53)
	}
	flush := func() {
		if len(rows) == 0 {
			return
		}
		var recs []int64
		var names, units, dates, sources, quals, origins []string
		var qtys []float64
		for _, r := range rows {
			recs = append(recs, int64(r.receipt))
			names, units, dates = append(names, r.metric), append(units, r.unit), append(dates, r.date)
			sources, quals, origins = append(sources, r.source), append(quals, r.quality), append(origins, r.origin)
			qtys = append(qtys, r.qty)
		}
		if _, err := db.pool.Exec(ctx, `
			INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality, origin)
			SELECT u.r, u.n, u.un, u.d, u.q, u.s, u.ql, u.o
			  FROM unnest($1::bigint[], $2::text[], $3::text[], $4::text[], $5::float8[], $6::text[], $7::text[], $8::text[]) AS u(r, n, un, d, q, s, ql, o)
			ON CONFLICT DO NOTHING`, recs, names, units, dates, qtys, sources, quals, origins); err != nil {
			t.Fatalf("seed points: %v", err)
		}
		rows = rows[:0]
	}

	i := 0
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		i++
		off := "+0100"
		if d.Month() >= 4 && d.Month() <= 10 {
			off = "+0200"
		}
		add := func(metric, unit string, h, m int, qty float64, source, quality string) {
			rows = append(rows, aggFixtureRow{metric: metric, unit: unit, date: aggDay(d, h, m, 0, off), source: source, quality: quality, origin: "live", qty: qty, receipt: rec(i)})
		}
		partial := i%7 == 3 // a partial sync: heart rate and steps only
		for h := 6; h <= 22; h++ {
			q := "ok"
			if h == 12 && i%19 == 0 {
				q = "suspect" // a confirmed-invalid hour for the average metrics
			}
			add("heart_rate", "bpm", h, 10, 55+rnd()*60, "Apple Watch", q)
			add("heart_rate", "bpm", h, 40, 55+rnd()*60, "Apple Watch", q)
		}
		if i%13 != 5 { // steps from two sources, minute rows, some days only one
			for h := 7; h <= 21; h += 2 {
				add("step_count", "count", h, 5, 100+rnd()*800, "Apple Watch", "ok")
				add("step_count", "count", h, 6, 100+rnd()*300, "Apple Watch", "ok")
				if i%3 != 0 {
					add("step_count", "count", h, 5, 80+rnd()*900, "iPhone", "ok")
				}
			}
		}
		if i%6 == 0 {
			// The same observation rendered in two offsets across midnight.
			rows = append(rows,
				aggFixtureRow{metric: "step_count", unit: "count", date: aggDay(d, 23, 30, 0, "+0100"), source: "Apple Watch", quality: "ok", origin: "live", qty: 321, receipt: rec(i)},
				aggFixtureRow{metric: "step_count", unit: "count", date: aggDay(d.AddDate(0, 0, 1), 0, 30, 0, "+0200"), source: "Apple Watch", quality: "ok", origin: "live", qty: 321, receipt: rec(i)})
		}
		if i%5 == 0 { // a step interval crossing midnight under one offset
			rows = append(rows,
				aggFixtureRow{metric: "step_count", unit: "count", date: aggDay(d, 23, 58, 0, off), source: "iPhone", quality: "ok", origin: "live", qty: 77, receipt: rec(i)},
				aggFixtureRow{metric: "step_count", unit: "count", date: aggDay(d.AddDate(0, 0, 1), 0, 2, 0, off), source: "iPhone", quality: "ok", origin: "live", qty: 41, receipt: rec(i)})
		}
		if i%13 == 5 { // no ordinary steps: some of these dates carry only archive samples
			for _, h := range []int{9, 14} {
				rows = append(rows, aggFixtureRow{metric: archiveSamplePrefix + "step_count", unit: "count", date: aggDay(d, h, 5, 0, off), source: "Apple Watch", quality: "ok", origin: "apple_health_xml", qty: 200 + rnd()*400, receipt: int(recXML)})
			}
		}
		if i%17 == 0 { // suspect step points whose cached hour should be withdrawn
			add("step_count", "count", 10, 31, 250, "Apple Watch", "suspect")
		}
		if !partial {
			if i%9 != 4 {
				add("heart_rate_variability", "ms", 6, 40, 40+rnd()*40, "Apple Watch", "ok")
				if i%5 == 1 {
					add("heart_rate_variability", "ms", 6, 45, 40+rnd()*40, "Oura", "ok")
				}
			}
			if i%11 != 6 {
				add("resting_heart_rate", "bpm", 7, 5, 50+rnd()*10, "Apple Watch", "ok")
			}
			for h := 8; h <= 20; h += 4 {
				add("active_energy", "kcal", h, 0, 20+rnd()*90, "Apple Watch", "ok")
				add("active_energy", "kcal", h, 0, 15+rnd()*90, "iPhone", "ok")
			}
			if i%10 != 3 {
				add("apple_exercise_time", "min", 12, 0, rnd()*40, "Apple Watch", "ok")
			}
			if i%4 == 1 {
				add("blood_oxygen_saturation", "%", 3, 0, 94+rnd()*5, "Apple Watch", "ok")
				add("respiratory_rate", "count/min", 3, 0, 12+rnd()*5, "Apple Watch", "ok")
			}
			if i%29 == 0 {
				add("vo2_max", "ml/kg/min", 9, 0, 38+rnd()*5, "Apple Watch", "ok")
			}
			if i%2 == 0 {
				add("basal_energy_burned", "kcal", 10, 0, 60+rnd()*20, "Apple Watch", "ok")
			}
			if i%13 != 2 { // sleep: staged watch night, sometimes a coarse competing source
				total := 6.0 + rnd()*2.5
				add("sleep_total", "hr", 7, 10, total, "Apple Watch", "ok")
				add("sleep_deep", "hr", 7, 10, total*0.16, "Apple Watch", "ok")
				add("sleep_rem", "hr", 7, 10, total*0.22, "Apple Watch", "ok")
				add("sleep_core", "hr", 7, 10, total*0.55, "Apple Watch", "ok")
				if i%8 != 0 { // some nights carry no awake row
					add("sleep_awake", "hr", 7, 10, total*0.07, "Apple Watch", "ok")
				}
				if i%7 == 0 {
					add("sleep_total", "hr", 7, 12, total-2.5, "RingConn", "ok")
					add("sleep_unspecified", "hr", 7, 12, total-2.5, "RingConn", "ok")
				}
				if i%31 == 0 { // fragments dropped by the midnight-summary dedup
					rows = append(rows,
						aggFixtureRow{metric: "sleep_total", unit: "hr", date: aggDay(d, 0, 0, 0, off), source: "Apple Watch", quality: "ok", origin: "live", qty: total, receipt: rec(i)},
						aggFixtureRow{metric: "sleep_total", unit: "hr", date: aggDay(d, 3, 0, 0, off), source: "Apple Watch", quality: "ok", origin: "live", qty: 1, receipt: rec(i)},
						aggFixtureRow{metric: "sleep_total", unit: "hr", date: aggDay(d, 0, 0, 0, off), source: "Archive", quality: "ok", origin: "apple_health_xml", qty: 5, receipt: int(recXML)})
				}
			}
			if i%37 == 0 { // single-source night: only sleep_total, no stages
				add("sleep_total", "hr", 6, 0, 5, "Solo", "ok")
			}
			if i%41 == 0 { // a multi-source night whose picked source emits only sleep_total (gate fails)
				add("sleep_total", "hr", 5, 0, 9, "Apple Watch Ultra", "ok")
				add("sleep_total", "hr", 5, 5, 8, "Aaa", "ok")
				add("sleep_deep", "hr", 5, 5, 1, "Aaa", "ok")
			}
			if i%23 == 0 { // unknown legacy sleep metrics keep their legacy SUM/AVG classification
				add("sleep_foo", "hr", 7, 0, 3, "Apple Watch", "ok")
				add("sleep_bar_avg", "hr", 7, 0, 2, "Apple Watch", "ok")
			}
		}
		if len(rows) > 40000 {
			flush()
		}
	}
	flush()

	// Pre-existing cache state.
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// Daily rows for every third date with arbitrary values (some on dates
	// without any input), including a retained sleep block and stale steps.
	exec(`INSERT INTO daily_scores (date, hrv_avg, rhr_avg, sleep_total, sleep_deep, sleep_rem, sleep_core, sleep_awake, sleep_unspecified, steps, calories, exercise_min, spo2_avg, vo2_avg, resp_avg, readiness, score_version, computed_at)
		SELECT to_char(d, 'YYYY-MM-DD'), 41, 52, 7.7, 1.1, 1.5, 4, 0.5, 0.2, 1234, 345, 17, 96, 40, 14, 66, 1, 'old'
		FROM generate_series($1::date, $2::date, interval '1 day') g(d) WHERE extract(doy FROM d)::int % 3 = 0`, aggFixtureFrom, aggFixtureTo)
	// Stale hourly rows: sleep-only hours whose source is gone (metric lives only in the cache),
	// a stale average hour and a stale unknown sleep hour.
	exec(`INSERT INTO hourly_metrics (metric_name, hour, source, avg_val, min_val, max_val, sample_count)
		SELECT m, to_char(d, 'YYYY-MM-DD')||' 04:00', 'Old', 1, 1, 1, 1
		FROM generate_series($1::date, $2::date, interval '1 day') g(d),
		     (VALUES ('sleep_total'),('sleep_deep'),('sleep_ghost'),('heart_rate'),('resting_heart_rate')) v(m)
		WHERE extract(doy FROM d)::int % 5 = 0`, aggFixtureFrom, aggFixtureTo)
	// Cached step hours for the suspect points (withdrawal needs the cached cell) and a stale cell.
	for k := 17; ; k += 17 {
		day := start.AddDate(0, 0, k-1)
		if day.After(end) {
			break
		}
		off := "+0100"
		if day.Month() >= 4 && day.Month() <= 10 {
			off = "+0200"
		}
		_ = off
		exec(`INSERT INTO hourly_metrics (metric_name, hour, source, avg_val, min_val, max_val, sample_count) VALUES ('step_count', $1, 'Apple Watch', 250, 250, 250, 1) ON CONFLICT DO NOTHING`, day.Format(isoDate)+" 10:00")
		exec(`INSERT INTO hourly_metrics (metric_name, hour, source, avg_val, min_val, max_val, sample_count) VALUES ('step_count', $1, 'Ghost', 99, 99, 99, 1) ON CONFLICT DO NOTHING`, day.Format(isoDate)+" 15:00")
		exec(`INSERT INTO daily_scores (date, steps, computed_at) VALUES ($1, 5000, 'old') ON CONFLICT(date) DO UPDATE SET steps=5000`, day.Format(isoDate))
	}
	// Pending HRV repairs with stale values.
	for k := 23; ; k += 29 {
		day := start.AddDate(0, 0, k-1)
		if day.After(end) {
			break
		}
		ds := day.Format(isoDate)
		hrvMarked = append(hrvMarked, ds)
		exec(`INSERT INTO settings(key,value,updated_at) VALUES ($1,'1',NOW()::text) ON CONFLICT(key) DO NOTHING`, hrvRepairKeyPrefix+ds)
		exec(`INSERT INTO hourly_metrics (metric_name, hour, source, avg_val, min_val, max_val, sample_count) VALUES ('heart_rate_variability', $1, 'Stale', 9, 9, 9, 1) ON CONFLICT DO NOTHING`, ds+" 05:00")
		exec(`INSERT INTO daily_scores (date, hrv_avg, computed_at) VALUES ($1, 99, 'old') ON CONFLICT(date) DO UPDATE SET hrv_avg=99`, ds)
	}
	return hrvMarked
}

// aggregateRows is one table's rows keyed by primary key with their columns.
type aggregateRows map[string]map[string]any

func loadAggregateRows(t *testing.T, db *DB, q string) aggregateRows {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	out := aggregateRows{}
	for rows.Next() {
		var key, js string
		if err := rows.Scan(&key, &js); err != nil {
			t.Fatal(err)
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(js), &m); err != nil {
			t.Fatal(err)
		}
		out[key] = m
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type aggregateSnapshot struct {
	hourly, daily aggregateRows
	markers       []string
	catalogHours  bool
}

func snapshotAggregates(t *testing.T, db *DB) aggregateSnapshot {
	t.Helper()
	s := aggregateSnapshot{
		hourly: loadAggregateRows(t, db, `SELECT metric_name||'|'||hour||'|'||source, to_jsonb(h)::text FROM hourly_metrics h`),
		daily:  loadAggregateRows(t, db, `SELECT date, to_jsonb(d)::text FROM daily_scores d`),
	}
	rows, err := db.pool.Query(context.Background(), `SELECT key FROM settings WHERE key LIKE $1 ORDER BY key`, hrvRepairKeyPrefix+"%")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		s.markers = append(s.markers, k)
	}
	rows.Close()
	return s
}

// aggregateTolerance is the allowed absolute difference per column. Everything
// not listed must match exactly; the listed columns are float sums whose
// accumulation order is not pinned by the SQL, so a last-bit difference of a
// REAL is accepted (1e-4 relative).
var aggregateTolerance = map[string]float64{
	"avg_val": 1e-4, "steps": 1e-4, "calories": 1e-4, "exercise_min": 1e-4,
	"sleep_total": 1e-4, "sleep_deep": 1e-4, "sleep_rem": 1e-4, "sleep_core": 1e-4, "sleep_awake": 1e-4, "sleep_unspecified": 1e-4,
}

type aggregateCompare struct{ exact, tolerated, rows int }

func compareAggregateRows(t *testing.T, label, table string, want, got aggregateRows, c *aggregateCompare) {
	t.Helper()
	if len(want) != len(got) {
		t.Errorf("%s: %s has %d rows, want %d", label, table, len(got), len(want))
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	bad := 0
	for _, k := range keys {
		w := want[k]
		g, ok := got[k]
		if !ok {
			if bad++; bad <= 5 {
				t.Errorf("%s: %s row %s missing", label, table, k)
			}
			continue
		}
		c.rows++
		for col, wv := range w {
			gv := g[col]
			if col == "computed_at" {
				// Volatile metadata: only whether it is set must agree, and a
				// value written in this run must not be the seeded 'old'.
				if (wv == nil) != (gv == nil) || (wv == "old") != (gv == "old") {
					if bad++; bad <= 5 {
						t.Errorf("%s: %s %s computed_at provenance differs: got %v want %v", label, table, k, gv, wv)
					}
				}
				continue
			}
			if fmt.Sprint(wv) == fmt.Sprint(gv) {
				c.exact++
				continue
			}
			wf, wok := wv.(float64)
			gf, gok := gv.(float64)
			if tol, has := aggregateTolerance[col]; has && wok && gok && math.Abs(wf-gf) <= tol*math.Max(1, math.Abs(wf)) {
				c.tolerated++
				continue
			}
			if bad++; bad <= 5 {
				t.Errorf("%s: %s %s.%s = %v, want %v", label, table, k, col, gv, wv)
			}
		}
		for col := range g {
			if _, ok := w[col]; !ok {
				t.Errorf("%s: %s %s has extra column %s", label, table, k, col)
			}
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			if bad++; bad <= 5 {
				t.Errorf("%s: %s has extra row %s", label, table, k)
			}
		}
	}
}

func compareAggregateSnapshots(t *testing.T, label string, want, got aggregateSnapshot) aggregateCompare {
	t.Helper()
	var c aggregateCompare
	compareAggregateRows(t, label, "hourly_metrics", want.hourly, got.hourly, &c)
	compareAggregateRows(t, label, "daily_scores", want.daily, got.daily, &c)
	if strings.Join(want.markers, ",") != strings.Join(got.markers, ",") {
		t.Errorf("%s: remaining HRV markers %v, want %v", label, got.markers, want.markers)
	}
	return c
}

// aggregateUnitDriver applies the aggregate phase to [from,to] with protected
// dates (the unit-level scenarios, no journal involved).
type aggregateUnitDriver func(t *testing.T, db *DB, from, to string, protected map[string]bool)

func perDateDriver(t *testing.T, db *DB, from, to string, protected map[string]bool) {
	ctx := context.Background()
	dates, _ := aggregateRangeDates(from, to)
	for _, d := range dates {
		if protected[d] {
			continue
		}
		if err := db.runCacheTransaction(ctx, func(unit *DB) error { return unit.rebuildHistoricalAggregateDate(ctx, d) }); err != nil {
			t.Fatalf("per-date %s: %v", d, err)
		}
	}
}

func rangeDriver(span int, replay bool) aggregateUnitDriver {
	return func(t *testing.T, db *DB, from, to string, protected map[string]bool) {
		ctx := context.Background()
		dates, _ := aggregateRangeDates(from, to)
		for pass := 0; pass < map[bool]int{false: 1, true: 2}[replay]; pass++ {
			for i := 0; i < len(dates); i += span {
				j := min(i+span, len(dates)) - 1
				first, last := dates[i], dates[j]
				if err := db.runCacheTransaction(ctx, func(unit *DB) error {
					return unit.rebuildHistoricalAggregateRange(ctx, first, last, protected)
				}); err != nil {
					t.Fatalf("range %s..%s: %v", first, last, err)
				}
			}
		}
	}
}

// aggregateProtection places protected dates at the start, middle and end of a
// span-date batch and makes one batch fully protected.
func aggregateProtection(from string, span int) map[string]bool {
	dates, _ := aggregateRangeDates(from, aggFixtureTo)
	p := map[string]bool{}
	for b := 0; b+span <= len(dates) && b < span*20; b += span {
		switch (b / span) % 4 {
		case 0:
			p[dates[b]] = true
		case 1:
			p[dates[b+span/2]] = true
		case 2:
			p[dates[b+span-1]] = true
		case 3:
			if b/span == 7 { // a fully protected batch
				for k := 0; k < span; k++ {
					p[dates[b+k]] = true
				}
			}
		}
	}
	return p
}

func TestAggregateRangeMatchesPerDateUnit(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	type arm struct {
		snap  aggregateSnapshot
		pre   aggregateSnapshot
		marks []string
	}
	run := func(driver aggregateUnitDriver, span int) arm {
		db, cleanup := testDB(t)
		defer cleanup()
		marked := seedAggregateParityCorpus(t, db)
		from, _, _, err := db.CacheMaintenanceDateRange(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		protected := aggregateProtection(from, 32)
		// Protect a few marked dates too: their markers must survive the unit.
		for i, d := range marked {
			if i%3 == 0 {
				protected[d] = true
			}
		}
		pre := snapshotAggregates(t, db)
		driver(t, db, from, aggFixtureTo, protected)
		return arm{snap: snapshotAggregates(t, db), pre: pre, marks: marked}
	}
	want := run(perDateDriver, 32)
	if len(want.snap.hourly) < 20000 || len(want.snap.daily) < 400 {
		t.Fatalf("fixture too weak: %d hourly, %d daily rows", len(want.snap.hourly), len(want.snap.daily))
	}
	if len(want.snap.markers) == 0 || len(want.snap.markers) == len(want.marks) {
		t.Fatalf("fixture must leave some markers (protected) and consume others: %d of %d remain", len(want.snap.markers), len(want.marks))
	}
	for _, c := range []struct {
		name   string
		span   int
		replay bool
	}{{"span32", 32, false}, {"span32 replay (crash before cursor)", 32, true}, {"span8", 8, false}, {"span128", 128, false}, {"span1", 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			got := run(rangeDriver(c.span, c.replay), 32)
			cmp := compareAggregateSnapshots(t, c.name, want.snap, got.snap)
			t.Logf("%s: %d rows compared, %d column values exact, %d within tolerance", c.name, cmp.rows, cmp.exact, cmp.tolerated)
		})
	}
}

// TestAggregateRangeLeavesProtectedDatesAlone checks the protection itself, not
// only parity: every cache row of a protected date equals its seeded state.
func TestAggregateRangeLeavesProtectedDatesAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	marked := seedAggregateParityCorpus(t, db)
	from, _, _, _ := db.CacheMaintenanceDateRange(context.Background())
	protected := aggregateProtection(from, 32)
	for _, d := range marked {
		protected[d] = true
	}
	pre := snapshotAggregates(t, db)
	rangeDriver(32, false)(t, db, from, aggFixtureTo, protected)
	post := snapshotAggregates(t, db)
	for d := range protected {
		if !reflectEqualRow(pre.daily[d], post.daily[d]) {
			t.Errorf("protected daily row %s changed: %v -> %v", d, pre.daily[d], post.daily[d])
		}
	}
	for k, w := range pre.hourly {
		day := strings.SplitN(k, "|", 3)[1][:10]
		if protected[day] && !reflectEqualRow(w, post.hourly[k]) {
			t.Errorf("protected hourly row %s changed", k)
		}
	}
	for k, g := range post.hourly {
		day := strings.SplitN(k, "|", 3)[1][:10]
		if _, existed := pre.hourly[k]; !existed && protected[day] {
			t.Errorf("hourly row %v appeared on protected day %s", g, day)
		}
	}
	if len(post.markers) != len(marked) {
		t.Errorf("markers of protected dates were consumed: %d left of %d", len(post.markers), len(marked))
	}
}

func reflectEqualRow(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if fmt.Sprint(v) != fmt.Sprint(b[k]) {
			return false
		}
	}
	return true
}

// runAggregatePhaseThroughRunner drives the real runner (journal, gate,
// protection, cursor) and stops it at the end of the aggregate phase by
// cancelling the context when the first later phase starts.
func runAggregatePhaseThroughRunner(t *testing.T, db *DB, preUnits func(), failUnit func(first, last string) error) (units [][3]string, state CacheMaintenanceState) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldObs, oldAgg := maintenanceUnitObserver, maintenanceAggregateObserver
	defer func() { maintenanceUnitObserver, maintenanceAggregateObserver = oldObs, oldAgg }()
	maintenanceUnitObserver = func(phase, from, to string) {
		if phase != "aggregates" {
			cancel()
		}
	}
	maintenanceAggregateObserver = func(first, last string, eligible []string) error {
		units = append(units, [3]string{first, last, fmt.Sprint(len(eligible))})
		if failUnit != nil {
			return failUnit(first, last)
		}
		return nil
	}
	if preUnits != nil {
		preUnits()
	}
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	if err == nil {
		t.Fatal("the runner finished: later phases should have been cancelled")
	}
	st, lerr := db.LoadCacheMaintenance(context.Background())
	if lerr != nil {
		t.Fatal(lerr)
	}
	return units, st
}

func TestAggregateRangeMatchesPerDateThroughRunner(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	run := func(ranged bool, span int, replay bool, failUnit func(first, last string) error) (aggregateSnapshot, CacheMaintenanceState, [][3]string, map[string]bool) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedAggregateParityCorpus(t, db)
		ctx := context.Background()
		from, to, _, _ := db.CacheMaintenanceDateRange(ctx)
		defer func(r bool, c int) { maintenanceAggregatesRange, maintenanceAggregateChunkDates = r, c }(maintenanceAggregatesRange, maintenanceAggregateChunkDates)
		maintenanceAggregatesRange, maintenanceAggregateChunkDates = ranged, span
		// Durable foreground dates at the start, middle and end of batches,
		// plus a fully protected batch, and dates this process already applied.
		protected := aggregateProtection(from, 32)
		var durable []string
		applied := map[string]bool{}
		i := 0
		var keys []string
		for d := range protected {
			keys = append(keys, d)
		}
		sort.Strings(keys)
		for _, d := range keys {
			if i++; i%2 == 0 {
				applied[d] = true
			} else {
				durable = append(durable, d)
			}
		}
		if err := db.MarkCacheDirty(ctx, durable); err != nil {
			t.Fatal(err)
		}
		db.cacheAppliedGenerations = map[string]uint64{}
		for d := range applied {
			db.cacheAppliedGenerations[d] = 1
		}
		var units [][3]string
		var st CacheMaintenanceState
		pre := func() {
			if replay { // units committed before a crash, cursor still at the start
				// Inside a run the HRV-marked dates are durable foreground dates
				// (the runner restores their dirty entries before it begins).
				protected = maps.Clone(protected)
				for _, k := range snapshotAggregates(t, db).markers {
					protected[strings.TrimPrefix(k, hrvRepairKeyPrefix)] = true
				}
				for _, b := range [][2]string{{from, addDays(from, span-1)}, {addDays(from, span), addDays(from, 2*span-1)}} {
					b := b
					if err := db.runCacheTransaction(ctx, func(unit *DB) error {
						return unit.rebuildHistoricalAggregateRange(ctx, b[0], b[1], protected)
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		_ = to
		units, st = runAggregatePhaseThroughRunner(t, db, pre, failUnit)
		return snapshotAggregates(t, db), st, units, protected
	}
	want, wantState, _, _ := run(false, 1, false, nil)
	if wantState.Phase == CacheMaintenancePhaseAggregates {
		t.Fatalf("oracle did not finish the aggregate phase: %+v", wantState)
	}
	for _, c := range []struct {
		name   string
		span   int
		replay bool
	}{{"runner span32", 32, false}, {"runner span32 replay", 32, true}, {"runner span8", 8, false}} {
		t.Run(c.name, func(t *testing.T) {
			got, gotState, units, protected := run(true, c.span, c.replay, nil)
			cmp := compareAggregateSnapshots(t, c.name, want, got)
			t.Logf("%s: %d rows compared, %d exact, %d within tolerance, %d units", c.name, cmp.rows, cmp.exact, cmp.tolerated, len(units))
			if gotState.Phase != wantState.Phase || gotState.NextDate != wantState.NextDate || fmt.Sprint(gotState.Dirty) != fmt.Sprint(wantState.Dirty) || fmt.Sprint(gotState.ForegroundDates) != fmt.Sprint(wantState.ForegroundDates) {
				t.Errorf("journal differs: got %+v want %+v", gotState, wantState)
			}
			fully := 0
			for _, u := range units {
				if u[2] == "0" {
					fully++
				}
			}
			if c.span == 32 && fully == 0 {
				t.Errorf("no fully protected batch was observed (%d protected dates)", len(protected))
			}
		})
	}
}

func TestAggregateRangeLadderRetriesSmallerUnits(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	failures := 0
	// A serialization failure of every unit longer than 4 dates: 32 -> 8 -> 1.
	fail := func(first, last string) error {
		if daysBetween(first, last) > 4 {
			failures++
			return &pgconn.PgError{Code: "40001", Message: "injected"}
		}
		return nil
	}
	db, cleanup := testDB(t)
	defer cleanup()
	seedAggregateParityCorpus(t, db)
	defer func(r bool, c int) { maintenanceAggregatesRange, maintenanceAggregateChunkDates = r, c }(maintenanceAggregatesRange, maintenanceAggregateChunkDates)
	maintenanceAggregatesRange, maintenanceAggregateChunkDates = true, 32
	units, st := runAggregatePhaseThroughRunner(t, db, nil, fail)
	if failures == 0 || st.Phase == CacheMaintenancePhaseAggregates {
		t.Fatalf("ladder did not engage: failures=%d state=%+v", failures, st)
	}
	spans := map[int]bool{}
	for _, u := range units {
		spans[daysBetween(u[0], u[1])] = true
	}
	if !spans[32] || !spans[8] || !spans[1] || spans[2] {
		t.Fatalf("unit spans = %v, want 32, 8 and 1 (no other)", spans)
	}
}

func addDays(date string, n int) string {
	d, _ := time.Parse(isoDate, date)
	return d.AddDate(0, 0, n).Format(isoDate)
}

func insertAggregateFixtureRows(t *testing.T, db *DB, rows []aggFixtureRow) {
	t.Helper()
	for _, r := range rows {
		if _, err := db.pool.Exec(context.Background(), `
			INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality, origin)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, r.receipt, r.metric, r.unit, r.date, r.qty, r.source, r.quality, r.origin); err != nil {
			t.Fatalf("seed point %+v: %v", r, err)
		}
	}
}

// seedMetricSubsetFixture puts metrics on only some dates of one batch:
// ordinary steps on Jan 1 and only archive step samples on Jan 2 (the per-date
// lookup selects step_count for Jan 1 but not for Jan 2), heart rate on Jan 1
// and 3, and a sleep metric that lives only in the cache on Jan 3.
func seedMetricSubsetFixture(t *testing.T, db *DB) {
	t.Helper()
	live := int(insertTestRawRecord(t, db, "subset-live"))
	xml, err := db.InsertRaw(Record{AutomationName: "subset-xml", ContentType: "apple-health-import", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	row := func(metric, unit, date string, qty float64, origin string, receipt int) aggFixtureRow {
		return aggFixtureRow{metric: metric, unit: unit, date: date, source: "Apple Watch", quality: "ok", origin: origin, qty: qty, receipt: receipt}
	}
	archive := archiveSamplePrefix + "step_count"
	insertAggregateFixtureRows(t, db, []aggFixtureRow{
		row("step_count", "count", "2024-01-01 09:05:00 +0100", 300, "live", live),
		row("step_count", "count", "2024-01-01 15:05:00 +0100", 200, "live", live),
		row(archive, "count", "2024-01-02 09:05:00 +0100", 400, "apple_health_xml", int(xml)),
		row(archive, "count", "2024-01-02 14:05:00 +0100", 250, "apple_health_xml", int(xml)),
		row(archive, "count", "2024-01-03 10:05:00 +0100", 150, "apple_health_xml", int(xml)),
		row("heart_rate", "bpm", "2024-01-01 10:10:00 +0100", 61, "live", live),
		row("heart_rate", "bpm", "2024-01-03 10:10:00 +0100", 64, "live", live),
	})
	if _, err := db.pool.Exec(context.Background(), `
		INSERT INTO hourly_metrics (metric_name, hour, source, avg_val, min_val, max_val, sample_count)
		VALUES ('sleep_total', '2024-01-03 04:00', 'Old', 1, 1, 1, 1),
		       ('heart_rate', '2024-01-02 04:00', 'Old', 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
}

// TestAggregateRangeScopesEachMetricToItsDates: a metric present on only some
// dates of a batch is rebuilt on exactly those dates, as the per-date lookup
// would select it. In particular step_count, whose writer also reads archive
// samples, must not write a Jan 2 hour because Jan 1 has ordinary steps.
func TestAggregateRangeScopesEachMetricToItsDates(t *testing.T) {
	const from, to = "2024-01-01", "2024-01-03"
	run := func(driver aggregateUnitDriver) aggregateSnapshot {
		db, cleanup := testDB(t)
		defer cleanup()
		seedMetricSubsetFixture(t, db)
		driver(t, db, from, to, nil)
		return snapshotAggregates(t, db)
	}
	want := run(perDateDriver)
	jan1, jan2 := 0, 0
	for k := range want.hourly {
		if strings.HasPrefix(k, "step_count|2024-01-01") {
			jan1++
		}
		if strings.HasPrefix(k, "step_count|2024-01-02") {
			jan2++
		}
	}
	if jan1 == 0 || jan2 != 0 {
		t.Fatalf("fixture no longer exercises the subset: per-date wrote %d Jan 1 and %d Jan 2 step_count hours, want >0 and 0", jan1, jan2)
	}
	for _, c := range []struct {
		name string
		span int
	}{{"span3", 3}, {"span2", 2}, {"span1", 1}} {
		t.Run(c.name, func(t *testing.T) {
			got := run(rangeDriver(c.span, false))
			compareAggregateSnapshots(t, c.name, want, got)
		})
	}
}

// TestAggregateUnitRechecksForegroundFlagUnderLock commits a durable foreground
// flag from another connection after the runner read the journal under the gate
// and before the unit locks the journal row. Both runner paths must then leave
// the flagged date's cache rows and its HRV repair marker untouched.
func TestAggregateUnitRechecksForegroundFlagUnderLock(t *testing.T) {
	const flagged = "2024-01-03"
	for _, ranged := range []bool{true, false} {
		t.Run(fmt.Sprintf("range=%v", ranged), func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			ctx := context.Background()
			seedMetricSubsetFixture(t, db)
			live := int(insertTestRawRecord(t, db, "flag-live"))
			var rows []aggFixtureRow
			for _, d := range []string{"2024-01-01", "2024-01-02", flagged, "2024-01-04", "2024-01-05"} {
				rows = append(rows,
					aggFixtureRow{metric: "heart_rate_variability", unit: "ms", date: d + " 06:40:00 +0100", source: "Apple Watch", quality: "ok", origin: "live", qty: 50, receipt: live},
					aggFixtureRow{metric: "resting_heart_rate", unit: "bpm", date: d + " 07:05:00 +0100", source: "Apple Watch", quality: "ok", origin: "live", qty: 55, receipt: live})
			}
			insertAggregateFixtureRows(t, db, rows)
			for _, q := range []string{
				`INSERT INTO hourly_metrics (metric_name, hour, source, avg_val, min_val, max_val, sample_count) VALUES
					('heart_rate_variability', '` + flagged + ` 05:00', 'Stale', 9, 9, 9, 1),
					('resting_heart_rate', '` + flagged + ` 05:00', 'Stale', 9, 9, 9, 1)`,
				`INSERT INTO daily_scores (date, hrv_avg, rhr_avg, steps, computed_at) VALUES ('` + flagged + `', 99, 99, 1, 'old'), ('2024-01-02', 99, 99, 1, 'old')`,
			} {
				if _, err := db.pool.Exec(ctx, q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			pre := snapshotAggregates(t, db)

			defer func(r bool, hook func(first, last string)) {
				maintenanceAggregatesRange, maintenanceAggregateBeforeLock = r, hook
			}(maintenanceAggregatesRange, maintenanceAggregateBeforeLock)
			maintenanceAggregatesRange = ranged
			fired := false
			maintenanceAggregateBeforeLock = func(first, last string) {
				if fired || flagged < first || flagged > last {
					return
				}
				fired = true
				// Another connection: a foreground HRV withdrawal commits its
				// repair marker and flag while the unit has not yet locked the
				// journal row. (A marker present at run start would already make
				// the date foreground at the gate read.)
				if _, err := db.pool.Exec(context.Background(), `INSERT INTO settings(key,value,updated_at) VALUES ($1,'1',NOW()::text)`, hrvRepairKeyPrefix+flagged); err != nil {
					t.Errorf("foreground marker: %v", err)
				}
				if err := db.MarkCacheDirty(context.Background(), []string{flagged}); err != nil {
					t.Errorf("foreground flag: %v", err)
				}
			}
			runAggregatePhaseThroughRunner(t, db, nil, nil)
			if !fired {
				t.Fatal("the hook never saw the flagged date")
			}
			post := snapshotAggregates(t, db)
			if !reflectEqualRow(pre.daily[flagged], post.daily[flagged]) {
				t.Errorf("flagged daily row changed: %v -> %v", pre.daily[flagged], post.daily[flagged])
			}
			for k, w := range pre.hourly {
				if strings.Contains(k, "|"+flagged) && !reflectEqualRow(w, post.hourly[k]) {
					t.Errorf("flagged hourly row %s changed or removed", k)
				}
			}
			for k := range post.hourly {
				if _, existed := pre.hourly[k]; !existed && strings.Contains(k, "|"+flagged) {
					t.Errorf("hourly row %s appeared on the flagged date", k)
				}
			}
			if strings.Join(post.markers, ",") != hrvRepairKeyPrefix+flagged {
				t.Errorf("HRV markers after the run = %v, want the flagged date's marker kept", post.markers)
			}
			// The unit itself ran: an unflagged date was rebuilt.
			if post.daily["2024-01-02"]["computed_at"] == "old" {
				t.Errorf("unflagged 2024-01-02 was not rebuilt: %v", post.daily["2024-01-02"])
			}
		})
	}
}
