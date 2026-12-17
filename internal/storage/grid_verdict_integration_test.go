package storage

import (
	"context"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// gridMorning writes one day whose first awake hour (7) has the given morning
// capacity as bank + drain, after sleep_pending hours.
func gridMorning(t *testing.T, db *DB, date string, morning float64, flags []string) {
	t.Helper()
	for h := 0; h < 7; h++ {
		gridHour(t, db, date, h, 10, 0.0, nil, nil, nil, []string{"sleep_pending"})
	}
	gridHour(t, db, date, 7, int(morning)-3, 3.0+morning-float64(int(morning)), nil, nil, nil, flags)
}

type gridVerdictRow struct {
	verdict, reason, mode string
	rest, recovery, push  int
	used                  int
}

func gridVerdictOf(t *testing.T, db *DB, date string, flags []string, confidence, pattern any) *gridVerdictRow {
	t.Helper()
	q := `select verdict, reason, mode, rest, recovery, push, used_days from (` + dbtmetrics.GridEnergyVerdictSQL(
		`grid_hourly_composites`,
		`(select $1::text as date, $2::text[] as flags, $3::text as confidence, $4::text as pattern)`) + `) v`
	var r gridVerdictRow
	err := db.pool.QueryRow(context.Background(), q, date, flags, confidence, pattern).
		Scan(&r.verdict, &r.reason, &r.mode, &r.rest, &r.recovery, &r.push, &r.used)
	if err != nil {
		if err.Error() == "no rows in result set" {
			return nil
		}
		t.Fatal(err)
	}
	return &r
}

func TestGridEnergyVerdict(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	d := func(back int) string { return gridDay(today, back) }

	// Cold start: no earlier mornings -> default bands 40/70/90.
	gridMorning(t, db, d(0), 65, nil)
	if v := gridVerdictOf(t, db, d(0), nil, nil, nil); v == nil || v.mode != "default_warmup" ||
		v.rest != 40 || v.recovery != 70 || v.verdict != "active_recovery" || v.reason != "low_capacity" {
		t.Fatalf("cold start: %+v", v)
	}

	// 25 earlier mornings 60..84: provisional bands (p10/p30/p70 truncated).
	for i := 1; i <= 25; i++ {
		gridMorning(t, db, d(i), float64(59+i), nil)
	}
	v := gridVerdictOf(t, db, d(0), nil, nil, nil)
	if v == nil || v.mode != "provisional_compatible_formula_warmup" || v.used != 25 || v.rest != 62 || v.recovery != 67 || v.push != 76 {
		t.Fatalf("provisional: %+v", v)
	}
	if v.verdict != "active_recovery" { // 65 <= 67
		t.Fatalf("provisional verdict: %+v", v)
	}

	// A held night (missing_sleep_input) and an energy_stale morning leave the
	// sample and give no verdict for their own date.
	gridExec(t, db, `update grid_hourly_composites set flags = array['missing_sleep_input'] where date = $1 and local_hour = 7`, d(1))
	if v := gridVerdictOf(t, db, d(1), nil, nil, nil); v != nil {
		t.Fatalf("held night has a verdict: %+v", v)
	}
	if v := gridVerdictOf(t, db, d(0), nil, nil, nil); v == nil || v.used != 24 {
		t.Fatalf("held night stays out of the sample: %+v", v)
	}

	// 35 mornings: personal bands from the grid alone.
	for i := 26; i <= 35; i++ {
		gridMorning(t, db, d(i), float64(59+i%25), nil)
	}
	if v := gridVerdictOf(t, db, d(0), nil, nil, nil); v == nil || v.mode != "personal_latest_formula" || v.used != 34 {
		t.Fatalf("personal: %+v", v)
	}

	// Safety caps from the live inputs: illness high -> rest, moderate ->
	// active_recovery; illness_signature flag -> rest; recovery_debt caps a
	// moderate day at active_recovery.
	gridMorning(t, db, d(40), 99, nil) // outside nothing; a fresh high morning for today
	gridExec(t, db, `delete from grid_hourly_composites where date = $1`, d(0))
	gridMorning(t, db, d(0), 95, nil)
	if v := gridVerdictOf(t, db, d(0), nil, nil, nil); v == nil || v.verdict != "moderate" {
		t.Fatalf("high morning: %+v", v)
	}
	for _, c := range []struct {
		flags      []string
		confidence any
		want       string
	}{
		{nil, "high", "rest"},
		{nil, "moderate", "active_recovery"},
		{[]string{"illness_signature"}, nil, "rest"},
		{[]string{"recovery_debt"}, nil, "active_recovery"},
	} {
		if v := gridVerdictOf(t, db, d(0), c.flags, c.confidence, nil); v == nil || v.verdict != c.want {
			t.Errorf("caps %v/%v: %+v, want %s", c.flags, c.confidence, v, c.want)
		}
	}
}
