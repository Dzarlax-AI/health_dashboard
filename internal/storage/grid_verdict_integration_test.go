package storage

import (
	"context"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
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

// TestGridVerdictStoredRows checks the rows the grid pass stores (grid rule 5):
// each equals the macro over the same hours with the day's stress flags
// (daily_scores, without the retired parasympathetic_rebound) and stored
// illness; a held morning keeps no row; only today is provisional; the briefing
// reads the stored row.
func TestGridVerdictStoredRows(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	d := func(back int) string { return gridDay(today, back) }
	for i := 0; i <= 30; i++ {
		gridMorning(t, db, d(i), float64(60+i%25), nil)
		gridDaily(t, db, d(i), 50, nil, nil, nil, nil)
	}
	// d(0): a high morning with recovery_debt and the retired flag; d(2): stored
	// moderate illness; d(3): a held night.
	gridExec(t, db, `delete from grid_hourly_composites where date = $1`, d(0))
	gridMorning(t, db, d(0), 95, nil)
	gridExec(t, db, `insert into daily_scores (date, stress_flags) values ($1, array['recovery_debt','parasympathetic_rebound'])
		on conflict (date) do update set stress_flags = excluded.stress_flags`, d(0))
	gridExec(t, db, `insert into grid_daily_illness (date, confidence, pattern, suspicion, rule_version, computed_at)
		values ($1, 'moderate', null, '{}', 1, now())`, d(2))
	gridExec(t, db, `update grid_hourly_composites set flags = array['missing_sleep_input'] where date = $1 and local_hour = 7`, d(3))

	if err := db.rebuildGridVerdict(ctx, d(10), d(0)); err != nil {
		t.Fatal(err)
	}
	for back := 10; back >= 0; back-- {
		date := d(back)
		var flags []string
		var conf, pattern any
		switch back {
		case 0:
			flags = []string{"recovery_debt"}
		case 2:
			conf = "moderate"
		}
		want := gridVerdictOf(t, db, date, flags, conf, pattern)
		var got gridVerdictRow
		var provisional bool
		var storedFlags []string
		err := db.pool.QueryRow(ctx, `select verdict, reason, band_mode, band_rest, band_recovery, band_push, band_used_days, provisional, stress_flags
			from grid_daily_verdict where date = $1`, date).
			Scan(&got.verdict, &got.reason, &got.mode, &got.rest, &got.recovery, &got.push, &got.used, &provisional, &storedFlags)
		if want == nil {
			if err == nil {
				t.Fatalf("%s: stored a verdict for a held morning", date)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", date, err)
		}
		if got != *want {
			t.Fatalf("%s: stored %+v, macro %+v", date, got, *want)
		}
		if provisional != (back == 0) {
			t.Fatalf("%s: provisional = %v", date, provisional)
		}
		if back == 0 && (len(storedFlags) != 1 || storedFlags[0] != "recovery_debt") {
			t.Fatalf("today's flags = %v", storedFlags)
		}
	}
	var v0, v2 string
	if err := db.pool.QueryRow(ctx, `select verdict from grid_daily_verdict where date = $1`, d(0)).Scan(&v0); err != nil || v0 != "active_recovery" {
		t.Fatalf("recovery_debt on a high morning: %q, %v", v0, err)
	}
	if err := db.pool.QueryRow(ctx, `select verdict from grid_daily_verdict where date = $1`, d(2)).Scan(&v2); err != nil || v2 == "moderate" {
		t.Fatalf("stored moderate illness did not cap: %q, %v", v2, err)
	}
	// Rows outside the rebuilt range are untouched, and a rebuild replaces its range.
	var n int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_daily_verdict where date < $1`, d(10)).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows outside the range: %d, %v", n, err)
	}
	gridExec(t, db, `update grid_hourly_composites set flags = array['missing_sleep_input'] where date = $1 and local_hour = 7`, d(5))
	if err := db.rebuildGridVerdict(ctx, d(5), d(5)); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_daily_verdict where date = $1`, d(5)).Scan(&n); err != nil || n != 0 {
		t.Fatalf("held morning kept its old row: %d, %v", n, err)
	}

	// The briefing takes the stored row, not the live flags it is given.
	resp := &health.BriefingResponse{Date: d(0), EnergyBank: &health.EnergyBank{}}
	if ok, err := db.applyGridVerdict(ctx, resp, "", "", health.GetStrings("en")); err != nil || !ok || resp.EnergyBank.ActionVerdict != "active_recovery" {
		t.Fatalf("briefing verdict = %q, %v, %v", resp.EnergyBank.ActionVerdict, ok, err)
	}
}
