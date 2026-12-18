package storage

import (
	"context"
	"slices"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func gridReadSetup(t *testing.T) (*DB, func(), string) {
	t.Helper()
	db, cleanup := testDB(t)
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		cleanup()
		t.Fatal(err)
	}
	return db, cleanup, time.Now().UTC().Format("2006-01-02")
}

func gridDay(today string, back int) string {
	t, _ := time.Parse("2006-01-02", today)
	return t.AddDate(0, 0, -back).Format("2006-01-02")
}

func gridExec(t *testing.T, db *DB, q string, args ...any) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func gridHour(t *testing.T, db *DB, date string, hour int, bank, drain any, rest any, load any, stress any, flags []string) {
	t.Helper()
	if flags == nil {
		flags = []string{}
	}
	gridExec(t, db, `insert into grid_hourly_composites (date, local_hour, hour_utc, energy_bank, energy_drain,
		rest_hour, load_pct, load_f4, day_stress_so_far, flags, computed_at)
		values ($1,$2, ($1::date + make_interval(hours => $2))::timestamp at time zone 'UTC', $3,$4,$5,$6::real,round($6::real)::smallint,$7,$8, now())`,
		date, hour, bank, drain, rest, load, stress, flags)
}

func gridDaily(t *testing.T, db *DB, date string, eod, load, stress, rest any, flags []string) {
	t.Helper()
	if flags == nil {
		flags = []string{}
	}
	gridExec(t, db, `insert into grid_daily_composites (date, energy_eod, load_pct, load_f4, day_stress, rest_hours, flags, computed_at)
		values ($1,$2,$3::real,round($3::real)::smallint,$4,$5,$6, now())`, date, eod, load, stress, rest, flags)
}

func TestGridReadEnergyDays(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	d1, d3 := gridDay(today, 3), gridDay(today, 1)
	// d1: past, capacity from hour 7 (hours 0..6 sleep_pending), cumulative drain 30 at hour 23.
	for h := 0; h < 24; h++ {
		var fl []string
		bank := 50
		if h < 7 {
			fl = []string{"sleep_pending"}
		} else {
			bank = 80 - (h - 7)
		}
		gridHour(t, db, d1, h, bank, float64(h)*1.5-0.2, nil, nil, nil, fl)
	}
	gridDaily(t, db, d1, 64, nil, nil, nil, nil)
	// d2: gap day (no rows). d3: daily row without energy_eod: skipped.
	gridDaily(t, db, d3, nil, 40.0, nil, nil, nil)
	// today: hours 0..9 completed.
	for h := 0; h < 10; h++ {
		var fl []string
		var bank any = 55
		if h < 6 {
			fl = []string{"sleep_pending"}
		} else {
			bank = 70 - h
		}
		gridHour(t, db, today, h, bank, 2.0*float64(h), nil, nil, nil, fl)
	}
	gridHour(t, db, today, 10, nil, nil, nil, nil, nil, nil) // null bank: not the EOD hour

	got, err := db.GridEnergyDays(ctx, gridDay(today, 5), today)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 days (gap and null-eod days absent), got %+v", got)
	}
	p := got[0]
	if p.Date != d1 || p.EOD != 64 || p.Partial || p.AsOfHour != nil {
		t.Fatalf("past day: %+v", p)
	}
	// The morning bank before the drain: bank 80 + drain 10.3 of the first
	// non-sleep_pending hour (7) = 90.3.
	if p.Capacity == nil || *p.Capacity != 90 {
		t.Fatalf("capacity must be bank + drain of the first non-sleep_pending hour: %+v", p.Capacity)
	}
	if p.Drain == nil || *p.Drain != 34 { // 23*1.5-0.2 = 34.3
		t.Fatalf("drain is the value at the EOD hour: %+v", p.Drain)
	}
	n := got[1]
	if n.Date != today || n.EOD != 61 || !n.Partial || n.AsOfHour == nil || *n.AsOfHour != 9 {
		t.Fatalf("today: %+v", n)
	}
	if n.Capacity == nil || *n.Capacity != 76 || n.Drain == nil || *n.Drain != 18 {
		t.Fatalf("today capacity/drain: %+v %+v", n.Capacity, n.Drain)
	}

	hours, err := db.GridEnergyHours(ctx, today, today)
	if err != nil || len(hours) != 10 {
		t.Fatalf("hours %v %d", err, len(hours))
	}
	if !slices.Contains(hours[0].Flags, "sleep_pending") || hours[9].Bank != 61 || hours[9].LocalHour != 9 || !hours[0].HourUTC.Before(hours[9].HourUTC) {
		t.Fatalf("hours %+v", hours)
	}
}

func TestGridReadDaySignalsStates(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	dIdx, dCold, dIns, dMiss, dEmpty, dLoad := gridDay(today, 7), gridDay(today, 6), gridDay(today, 5), gridDay(today, 4), gridDay(today, 3), gridDay(today, 2)
	gridDaily(t, db, dIdx, nil, 55.5, 25.0, 6, []string{"stress_elevated", "other"})
	gridDaily(t, db, dCold, nil, 30.0, nil, 5, []string{"stress_cold_baseline"})
	gridDaily(t, db, dIns, nil, 20.0, 50.0, 2, []string{"stress_insufficient_rest_hours"}) // number hidden: < 4 rest hours
	gridDaily(t, db, dMiss, nil, nil, nil, nil, []string{"stress_missing_steps"})
	gridDaily(t, db, dEmpty, 40, nil, nil, nil, nil) // energy only: absent from signals
	gridDaily(t, db, dLoad, nil, 10.0, nil, nil, nil)

	got, err := db.GridDaySignals(ctx, dIdx, gridDay(today, 1))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]int{}
	for i, g := range got {
		by[g.Date] = i
	}
	if _, ok := by[dEmpty]; ok || len(got) != 5 {
		t.Fatalf("gap/empty day must be absent: %+v", got)
	}
	g := got[by[dIdx]]
	if g.StressState != "index" || g.DayStress == nil || *g.DayStress != 25 || !g.StressElevated || g.Partial ||
		g.LoadPct == nil || *g.LoadPct != 55.5 || g.RestHours == nil || *g.RestHours != 6 ||
		!slices.Equal(g.StressFlags, []string{"stress_elevated"}) {
		t.Fatalf("index: %+v", g)
	}
	if g := got[by[dCold]]; g.StressState != "cold_baseline" || g.DayStress != nil {
		t.Fatalf("cold: %+v", g)
	}
	if g := got[by[dIns]]; g.StressState != "insufficient" || g.DayStress != nil {
		t.Fatalf("insufficient: %+v", g)
	}
	if g := got[by[dMiss]]; g.StressState != "missing_steps" {
		t.Fatalf("missing steps: %+v", g)
	}
	if g := got[by[dLoad]]; g.StressState != "none" || g.LoadPct == nil || g.DayStress != nil {
		t.Fatalf("load only: %+v", g)
	}
}

func TestGridReadDaySignalsToday(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()

	// No rows at all: absent, and latest is nil.
	if got, err := db.GridDaySignals(ctx, today, today); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %+v", err, got)
	}
	if l, err := db.GridLatestDaySignals(ctx); err != nil || l != nil {
		t.Fatalf("latest empty: %v %+v", err, l)
	}

	// Accruing: hours exist, none is a rest hour, no stress number.
	gridHour(t, db, today, 7, 60, 0.0, false, 5.0, nil, nil)
	gridHour(t, db, today, 8, 59, 1.0, false, 8.0, nil, nil)
	g := onlyDay(t, db, today)
	if g.StressState != "accruing" || g.AsOfHour == nil || *g.AsOfHour != 8 || !g.Partial || g.LoadPct == nil || *g.LoadPct != 8 ||
		g.RestHours == nil || *g.RestHours != 0 || g.DayStress != nil {
		t.Fatalf("accruing: %+v", g)
	}

	// Preliminary: 2 rest hours, a stress number on the row is hidden.
	gridExec(t, db, `update grid_hourly_composites set rest_hour = true where date=$1 and local_hour in (7,8)`, today)
	gridExec(t, db, `update grid_hourly_composites set day_stress_so_far = 40 where date=$1 and local_hour = 8`, today)
	g = onlyDay(t, db, today)
	if g.StressState != "preliminary" || g.DayStress != nil || g.RestHours == nil || *g.RestHours != 2 {
		t.Fatalf("preliminary must hide the number: %+v", g)
	}

	// Index: 4 rest hours, number shown, flags from hourly row plus daily row.
	gridHour(t, db, today, 9, 58, 2.0, true, 9.0, 33.0, []string{"stress_elevated", "stale_stress"})
	gridHour(t, db, today, 10, 57, 3.0, true, 12.0, 35.0, []string{"stress_elevated"})
	gridDaily(t, db, today, nil, nil, nil, nil, []string{"stress_stale_p90"})
	g = onlyDay(t, db, today)
	if g.StressState != "index" || g.DayStress == nil || *g.DayStress != 35 || *g.AsOfHour != 10 || !g.StressElevated ||
		*g.RestHours != 4 || !slices.Equal(g.StressFlags, []string{"stress_elevated", "stress_stale_p90"}) {
		t.Fatalf("index today: %+v", g)
	}
}

func onlyDay(t *testing.T, db *DB, date string) health.DaySignals {
	t.Helper()
	got, err := db.GridDaySignals(context.Background(), date, date)
	if err != nil || len(got) != 1 {
		t.Fatalf("day %s: %v %+v", date, err, got)
	}
	return got[0]
}

func TestGridReadLatestFallsBackToPastDay(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	old, newer := gridDay(today, 5), gridDay(today, 2)
	gridDaily(t, db, old, nil, 11.0, 30.0, 6, nil)
	gridDaily(t, db, newer, nil, 22.0, 45.0, 7, nil)
	gridDaily(t, db, gridDay(today, 1), 50, nil, nil, nil, nil) // energy only: skipped
	l, err := db.GridLatestDaySignals(ctx)
	if err != nil || l == nil {
		t.Fatalf("%v %+v", err, l)
	}
	if l.Date != newer || l.Partial || l.AsOfHour != nil || l.StressState != "index" || *l.LoadPct != 22 {
		t.Fatalf("fallback: %+v", l)
	}
	// Today appears: today wins.
	gridHour(t, db, today, 3, 60, 0.0, false, 4.0, nil, nil)
	l, err = db.GridLatestDaySignals(ctx)
	if err != nil || l == nil || l.Date != today || !l.Partial {
		t.Fatalf("today: %v %+v", err, l)
	}
}

// The load ring: the newest day with a load, never a later day without one.
func TestLatestLoadValue(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if v, err := db.latestLoadValue(t.Context(), "2026-12-18"); err != nil || v != nil {
		t.Fatalf("empty grid: %+v %v", v, err)
	}
	for date, load := range map[string]any{"2026-12-16": 146.5, "2026-12-17": nil, "2026-12-19": 20} {
		gridExec(t, db, `insert into grid_daily_composites (date, load_pct, flags, computed_at) values ($1,$2,'{}',now())`, date, load)
	}
	v, err := db.latestLoadValue(t.Context(), "2026-12-18")
	if err != nil || v == nil || v.Date != "2026-12-16" || v.Value < 146.4 || v.Value > 146.6 {
		t.Fatalf("latest load: %+v %v", v, err)
	}
}

func TestLatestSleepScore(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if v, err := db.latestSleepScore(t.Context(), "2026-12-18"); err != nil || v != nil {
		t.Fatalf("empty grid: %+v %v", v, err)
	}
	for date, quality := range map[string]string{
		"2026-12-15": `{"score_pct":81,"confidence":"final"}`,
		"2026-12-16": `{"score_pct":40,"confidence":"missing"}`,
		"2026-12-17": `{"confidence":"partial"}`,
		"2026-12-19": `{"score_pct":99,"confidence":"final"}`,
	} {
		gridExec(t, db, `insert into grid_daily_guidance (date, trends, sleep_quality, sections, rule_version, provisional, computed_at)
			values ($1,'{}',$2::jsonb,'{}',1,false,now())`, date, quality)
	}
	v, err := db.latestSleepScore(t.Context(), "2026-12-18")
	if err != nil || v == nil || v.Date != "2026-12-15" || v.Value != 81 {
		t.Fatalf("latest sleep score: %+v %v", v, err)
	}
}
