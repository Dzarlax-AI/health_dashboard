package storage

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

const (
	gridTestFrom = "2026-11-01"
	gridTestTo   = "2026-11-30"
	gridPhoneDay = "2026-11-10"
)

// seedGridMonth seeds a month of watch days (steps, active energy, heart rate)
// and one iPhone-only day, then builds the aggregates (daily_scores and the
// hourly caches) the grid reads.
func seedGridMonth(t *testing.T, db *DB) {
	t.Helper()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	var points []MetricPoint
	var dates []string
	start, _ := time.Parse(isoDate, gridTestFrom)
	for i := 0; i < 30; i++ {
		d := start.AddDate(0, 0, i).Format(isoDate)
		dates = append(dates, d)
		source := "Apple Watch"
		if d == gridPhoneDay {
			source = "iPhone"
		}
		for _, h := range []int{8, 12, 18} {
			stamp := fmt.Sprintf("%s %02d:10:00 +0000", d, h)
			points = append(points,
				MetricPoint{MetricName: "step_count", Units: "count", Date: stamp, Source: source, Qty: float64(800 + 40*i + 100*h/6)},
				MetricPoint{MetricName: "active_energy", Units: "kcal", Date: stamp, Source: source, Qty: float64(30 + i + h)},
			)
		}
		if source == "iPhone" {
			continue
		}
		for _, h := range []int{9, 10, 11, 12, 13, 14, 15, 16, 17} {
			for m := 0; m < 60; m += 5 {
				points = append(points, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: source,
					Date: fmt.Sprintf("%s %02d:%02d:00 +0000", d, h, m), Qty: float64(70 + (i+h+m)%9)})
			}
		}
	}
	insertHRVRepairPoints(t, db, points)
	if err := db.UpsertRecentCache(dates, false); err != nil {
		t.Fatal(err)
	}
}

func TestGridWriterRebuildRange(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seedGridMonth(t, db)
	if err := db.rebuildGridRange(ctx, gridTestFrom, gridTestTo); err != nil {
		t.Fatal(err)
	}

	// The hours of a day add up to daily_scores.
	rows, err := db.pool.Query(ctx, `select h.date, h.steps, d.steps from
		(select date, sum(steps) steps from grid_hourly_measured group by date) h join daily_scores d using (date) order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var date string
		var hs, ds *float64
		if err := rows.Scan(&date, &hs, &ds); err != nil {
			t.Fatal(err)
		}
		if hs == nil || ds == nil || math.Abs(*hs-*ds) > 0.5 {
			t.Fatalf("%s: grid hours sum %v, daily_scores %v", date, hs, ds)
		}
		n++
	}
	rows.Close()
	if n != 30 {
		t.Fatalf("compared %d days, want 30", n)
	}

	// An iPhone-only day is a phone_only day.
	var mode string
	if err := db.pool.QueryRow(ctx, `select source_mode from grid_daily_measured where date=$1`, gridPhoneDay).Scan(&mode); err != nil || mode != "phone_only" {
		t.Fatalf("source_mode of %s = %q, %v", gridPhoneDay, mode, err)
	}

	// The first week has no usual day yet: no load, with the reason.
	var pct *float32
	var flags []string
	if err := db.pool.QueryRow(ctx, `select load_pct, flags from grid_daily_composites where date='2026-11-05'`).Scan(&pct, &flags); err != nil {
		t.Fatal(err)
	}
	thin := false
	for _, f := range flags {
		thin = thin || f == "thin_baseline"
	}
	if pct != nil || !thin {
		t.Fatalf("2026-11-05 load_pct=%v flags=%v, want NULL with thin_baseline", pct, flags)
	}
	var later *float32
	if err := db.pool.QueryRow(ctx, `select load_pct from grid_daily_composites where date='2026-11-29'`).Scan(&later); err != nil || later == nil {
		t.Fatalf("2026-11-29 load_pct = %v, %v; want a value", later, err)
	}

	// Receipt: one hour's load recomputed from its stored inputs.
	const date, hour = "2026-11-25", 18
	var stored float32
	var sumSteps, sumKcal float64
	var medSteps, medKcal float64
	if err := db.pool.QueryRow(ctx, `select c.load_pct,
		(select sum(steps) from grid_hourly_measured m where m.date=c.date and m.local_hour<=c.local_hour),
		(select sum(active_kcal) from grid_hourly_measured m where m.date=c.date and m.local_hour<=c.local_hour),
		b.usual_steps_median, b.usual_kcal_median
		from grid_hourly_composites c join grid_daily_baselines b using (date) where c.date=$1 and c.local_hour=$2`, date, hour).
		Scan(&stored, &sumSteps, &sumKcal, &medSteps, &medKcal); err != nil {
		t.Fatal(err)
	}
	want := 100 * (0.5*sumSteps/medSteps + 0.5*sumKcal/medKcal)
	if math.Abs(float64(stored)-want) > 1e-3*math.Max(1, want) {
		t.Fatalf("load_pct %v, recomputed %v", stored, want)
	}

	// Chunks give the same result as one call (baselines read stored history).
	type snap struct {
		pct  *float32
		f4   *int16
		med  *float64
		days int16
	}
	read := func() map[string]snap {
		out := map[string]snap{}
		rs, err := db.pool.Query(ctx, `select c.date, c.load_pct, c.load_f4, b.usual_steps_median, b.steps_days
			from grid_daily_composites c join grid_daily_baselines b using (date)`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		for rs.Next() {
			var d string
			var s snap
			if err := rs.Scan(&d, &s.pct, &s.f4, &s.med, &s.days); err != nil {
				t.Fatal(err)
			}
			out[d] = s
		}
		return out
	}
	whole := read()
	for _, span := range [][2]string{{"2026-11-01", "2026-11-12"}, {"2026-11-13", "2026-11-30"}} {
		if err := db.rebuildGridRange(ctx, span[0], span[1]); err != nil {
			t.Fatal(err)
		}
	}
	chunked := read()
	if len(whole) != len(chunked) {
		t.Fatalf("rows whole %d, chunked %d", len(whole), len(chunked))
	}
	for d, w := range whole {
		c := chunked[d]
		same := w.days == c.days && ((w.pct == nil) == (c.pct == nil)) && ((w.f4 == nil) == (c.f4 == nil)) &&
			((w.med == nil) == (c.med == nil)) && (w.pct == nil || *w.pct == *c.pct) && (w.med == nil || *w.med == *c.med)
		if !same {
			t.Fatalf("%s differs: whole %+v chunked %+v", d, w, c)
		}
	}
}

func gridSentinel(t *testing.T, db *DB, dates ...string) {
	t.Helper()
	for _, d := range dates {
		if _, err := db.pool.Exec(context.Background(), `update grid_daily_composites set load_pct=-1 where date=$1`, d); err != nil {
			t.Fatal(err)
		}
	}
}

func gridSentinelKept(t *testing.T, db *DB, date string) bool {
	t.Helper()
	var pct *float32
	if err := db.pool.QueryRow(context.Background(), `select load_pct from grid_daily_composites where date=$1`, date).Scan(&pct); err != nil {
		t.Fatalf("%s: %v", date, err)
	}
	return pct != nil && *pct == -1
}

func TestGridSettlementOfDirtyDates(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seedGridMonth(t, db)
	if err := db.rebuildGridRange(ctx, gridTestFrom, gridTestTo); err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	gridSentinel(t, db, "2026-11-10", "2026-11-22", "2026-11-23", "2026-11-26", "2026-11-28", "2026-11-29", "2026-11-30")

	// 2026-11-10 is 20 days old (settled, cutoff 2026-11-23, but within the 56
	// energy-spillover days: the grid rebuilds from the cutoff), 2026-11-28 is 2
	// days old.
	if err := db.RepairHistoricalDependencies(ctx, []string{"2026-11-10", "2026-11-28"}, "UTC", today); err != nil {
		t.Fatal(err)
	}
	if !gridSentinelKept(t, db, "2026-11-10") {
		t.Fatal("a settled date was rewritten by the dirty-date path")
	}
	var pending int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_pending_settled where layer='grid' and date='2026-11-10'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("pending rows for 2026-11-10 = %d, %v", pending, err)
	}
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_pending_settled`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("pending rows = %d, %v; want only the settled date", pending, err)
	}
	for _, d := range []string{"2026-11-23", "2026-11-26", "2026-11-28", "2026-11-29", "2026-11-30"} {
		if gridSentinelKept(t, db, d) {
			t.Fatalf("%s was not rebuilt from the dirty date through today", d)
		}
	}
	if !gridSentinelKept(t, db, "2026-11-22") {
		t.Fatal("a date before the settlement cutoff was rebuilt")
	}

	// A dirty date of the settled period beyond the verdict spillover
	// (cutoff minus 181 days, the bands' 180 mornings) alone changes nothing
	// but the journal.
	gridSentinel(t, db, "2026-11-28")
	if err := db.RepairHistoricalDependencies(ctx, []string{"2026-05-25"}, "UTC", today); err != nil {
		t.Fatal(err)
	}
	if !gridSentinelKept(t, db, "2026-11-28") {
		t.Fatal("rebuilt although every dirty date was settled")
	}
}

// A full maintenance run (identity bump) rebuilds settled days too.
func TestGridMaintenanceUnitRebuildsSettledDays(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seedGridMonth(t, db)
	if err := db.rebuildGridRange(ctx, gridTestFrom, gridTestTo); err != nil {
		t.Fatal(err)
	}
	gridSentinel(t, db, "2026-11-10", "2026-11-11")
	err := db.runCacheTransaction(ctx, func(unit *DB) error {
		return unit.runMaintenanceUnit(ctx, "grid", gridTestFrom, gridTestTo, "UTC", time.UTC, gridTestFrom, gridTestTo)
	})
	if err != nil {
		t.Fatal(err)
	}
	if gridSentinelKept(t, db, "2026-11-10") || gridSentinelKept(t, db, "2026-11-11") {
		t.Fatal("full run left a settled date as it was")
	}
	var pending int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_pending_settled`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending rows = %d, %v; a full run settles nothing", pending, err)
	}
}

// Late samples just before the settlement cutoff can still change the night of
// the first unsettled wake date, the hourly energy reads daily values up to 56
// days earlier, the day stress rest hours up to 90 days earlier and the verdict
// bands the mornings of the 180 days before: such a date is only noted, and the
// grid rebuilds from the cutoff. Dates older than cutoff-181 are only noted.
func TestGridSettlementNightSpillover(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	today := "2026-05-20" // cutoff 2026-05-13
	start, err := db.settleGridDirty(ctx, []string{"2026-05-12"}, today)
	if err != nil || start != "2026-05-13" {
		t.Fatalf("spillover start = %q, %v; want 2026-05-13", start, err)
	}
	// 181 days before the cutoff still spills into the unsettled days (the
	// verdict bands read the mornings of the 180 days before a date).
	start, err = db.settleGridDirty(ctx, []string{"2025-11-13"}, today)
	if err != nil || start != "2026-05-13" {
		t.Fatalf("181-day spillover start = %q, %v; want 2026-05-13", start, err)
	}
	// Older than that is only noted.
	start, err = db.settleGridDirty(ctx, []string{"2025-11-12"}, today)
	if err != nil || start != "" {
		t.Fatalf("old date start = %q, %v; want none", start, err)
	}
	// A dirty today rebuilds from yesterday: yesterday's awake window may end today.
	start, err = db.settleGridDirty(ctx, []string{today}, today)
	if err != nil || start != "2026-05-19" {
		t.Fatalf("today start = %q, %v; want 2026-05-19", start, err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_pending_settled where date in ('2026-05-12','2025-11-13','2025-11-12')`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("pending settled rows = %d, %v; want 3", n, err)
	}
}

// Baseline nights the grid already holds come from the stored grid, not from
// the live series: a stored date without a night contributes nothing, a stored
// night contributes its stored value and cohort.
func TestGridNightZReadsStoredBaselineNights(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `
		insert into grid_daily_baselines (date, steps_days, kcal_days, hrv_cohort, rhr_cohort, rule_version, computed_at)
		values ('2026-05-01',0,0,'W | e | m','W | e | m',1,now()), ('2026-05-02',0,0,null,null,1,now());
		insert into grid_daily_composites (date, night_hrv, night_rhr, computed_at)
		values ('2026-05-01', 47.5, 52, now())`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}, profileGraphSchema: db.profileGraphSchema}
	if err := unit.gridNightZ(ctx, "2026-05-10", "2026-05-10"); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `select date, channel, value, cohort from `+gridNightTempTable+` order by date, channel`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var d, c, cohort string
		var v float64
		if err := rows.Scan(&d, &c, &v, &cohort); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %.1f %s", d, c, v, cohort))
	}
	rows.Close()
	want := []string{"2026-05-01 hr 52.0 W | e | m", "2026-05-01 hrv 47.5 W | e | m"}
	if strings.Join(got, ";") != strings.Join(want, ";") {
		t.Fatalf("observations = %q, want %q", got, want)
	}
}

// A rebuild that covers a settled date applies its correction: the obligation
// goes away; obligations outside the rebuilt range stay.
func TestGridRebuildClearsSettledObligations(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedGridMonth(t, db)
	ctx := context.Background()
	for _, d := range []string{"2026-11-05", "2026-10-20"} {
		if _, err := db.pool.Exec(ctx, `insert into grid_pending_settled (date, layer, noted_at) values ($1, 'grid', now())`, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.rebuildGridRange(ctx, gridTestFrom, gridTestTo); err != nil {
		t.Fatal(err)
	}
	var left []string
	rows, err := db.pool.Query(ctx, `select date from grid_pending_settled where layer = 'grid' order by date`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		left = append(left, d)
	}
	rows.Close()
	if len(left) != 1 || left[0] != "2026-10-20" {
		t.Fatalf("obligations left = %v; want [2026-10-20]", left)
	}
}
