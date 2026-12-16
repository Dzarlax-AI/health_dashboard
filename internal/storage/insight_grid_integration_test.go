package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// insight_today_v2 states the assembled grid day; it never re-derives it.
func TestInsightTodayV2StatesGridDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	now := time.Date(2026, 4, 2, 16, 30, 0, 0, time.UTC) // 18:30 Belgrade
	sql := dbtmetrics.InsightTodayV2SQL(`(select null::timestamptz as ts_bucket,''::text as date,0 as bank,'{}'::text[] as flags,6 as formula_version where false)`,
		`(select 'active_energy' metric_name,h as hour,'device' as source,val as avg_val from (values ('2026-04-02 10:00',20),('2026-04-02 15:00',35)) v(h,val)) a`)
	f := func(v float64) *float64 { return &v }
	i := func(v int) *int { return &v }
	run := func(sig *health.DaySignals) map[string]string {
		t.Helper()
		var date, state *string
		var elevated *bool
		if sig != nil {
			date, state, elevated = &sig.Date, &sig.StressState, &sig.StressElevated
		} else {
			sig = &health.DaySignals{}
		}
		rows, err := db.pool.Query(context.Background(), sql, now, "Europe/Belgrade", nil, nil, 55.0, 0.0,
			date, sig.AsOfHour, sig.LoadPct, sig.LoadF4, sig.DayStress, sig.RestHours, state, elevated)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
			var v [2]string
			return v, r.Scan(&v[0], &v[1])
		})
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, v := range out {
			m[v[0]] = v[1]
		}
		return m
	}
	got := run(&health.DaySignals{Date: "2026-04-02", AsOfHour: i(17), Partial: true, LoadPct: f(87.5), LoadF4: i(70), DayStress: f(37.5), RestHours: i(8), StressState: StressStateIndex, StressElevated: true})
	for id, part := range map[string]string{
		"today_activity_load": "Activity load by 18:00 is 88% of a usual whole day",
		"today_stress":        "Daytime stress index by 18:00 is 38 of 100: the share of 8 rest hours",
		"stress_coverage":     "By 18:00, 8 completed hours were rest hours",
		"today_load":          "Highest recorded active energy among completed hours during afternoon",
		"load_coverage":       "Among 2 completed hours",
	} {
		if !strings.Contains(got[id], part) {
			t.Fatalf("%s = %q, want %q (all %v)", id, got[id], part, got)
		}
	}
	if !strings.Contains(got["today_stress"], "above the personal usual level") {
		t.Fatal(got["today_stress"])
	}
	for _, s := range got {
		if strings.Contains(s, "load threshold") {
			t.Fatalf("formula 4 pulse wording in v2: %q", s)
		}
	}
	// Preliminary: no number before 4 rest hours; load falls back to load_f4.
	got = run(&health.DaySignals{Date: "2026-04-02", AsOfHour: i(9), LoadF4: i(41), RestHours: i(2), DayStress: nil, StressState: StressStatePreliminary})
	if !strings.HasPrefix(got["today_stress"], "Daytime stress is preliminary by 10:00: 2 rest hours so far") ||
		!strings.Contains(got["today_activity_load"], "is 41 of 100 against the 28-day averages") {
		t.Fatal(got)
	}
	got = run(&health.DaySignals{Date: "2026-04-02", AsOfHour: i(23), StressState: StressStateAccruing})
	if !strings.Contains(got["today_stress"], "still accruing by 00:00") || got["today_activity_load"] != "" || got["stress_coverage"] != "" {
		t.Fatal(got)
	}
	// Another day's signals and no signals state nothing about today.
	for _, sig := range []*health.DaySignals{{Date: "2026-04-01", LoadPct: f(50), DayStress: f(10), RestHours: i(6), StressState: StressStateIndex}, nil} {
		got = run(sig)
		if got["today_stress"] != "" || got["today_activity_load"] != "" || got["stress_coverage"] != "" || got["today_load"] == "" {
			t.Fatal(got)
		}
	}
}

func TestInsightEnergyHourV2ReadsGrid(t *testing.T) {
	db, cleanup, _ := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 4, 2, 14, 40, 0, 0, time.UTC) // nearest hour end 15:00 -> row 14
	sql := dbtmetrics.InsightEnergyHourV2SQL("grid_hourly_composites")
	for k := 1; k <= 30; k++ {
		d := gridDay("2026-04-02", k)
		var fl []string
		bank := 60
		switch {
		case k == 2:
			fl = []string{"sleep_pending"}
		case k == 3:
			bank = 10 // other hours do not count
		case k > 28:
			bank = 5 // outside the window
		}
		gridHour(t, db, d, 14, bank, nil, nil, nil, nil, fl)
		gridHour(t, db, d, 13, 99, nil, nil, nil, nil, nil)
		if k == 3 {
			gridExec(t, db, `update grid_hourly_composites set energy_bank = 10 where date = $1 and local_hour = 14`, d)
		}
	}
	var median float64
	var n int
	var direction string
	if err := db.pool.QueryRow(ctx, sql, now, "UTC", 50).Scan(&median, &n, &direction); err != nil {
		t.Fatal(err)
	}
	// 27 comparable days (k=2 is sleep_pending), one at 10, the rest at 60.
	if median != 60 || n != 27 || direction != "below" {
		t.Fatalf("median=%v n=%d direction=%s", median, n, direction)
	}
	// Fewer than 7 comparable days: no row.
	gridExec(t, db, `update grid_hourly_composites set flags = '{energy_stale}' where local_hour = 14 and date > $1`, gridDay("2026-04-02", 25))
	if err := db.pool.QueryRow(ctx, sql, now, "UTC", 50).Scan(&median, &n, &direction); err != pgx.ErrNoRows {
		t.Fatalf("thin history: %v n=%d", err, n)
	}
	if err := db.pool.QueryRow(ctx, sql, now, "UTC", 101).Scan(&median, &n, &direction); err != pgx.ErrNoRows {
		t.Fatal("out-of-range current", err)
	}
}

// todayObservations takes load and day stress from the briefing's grid day,
// and reads the assembler itself when the briefing has none.
func TestTodayObservationsUseGridDay(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().UTC()
	h := now.Hour() - 1
	if h < 4 {
		t.Skip("needs four completed hours of today")
	}
	for k := 0; k <= h; k++ {
		gridHour(t, db, today, k, nil, nil, k < 4 || k == h, 10.0+float64(k), nil, nil)
	}
	gridExec(t, db, `update grid_hourly_composites set day_stress_so_far = 25 where date = $1 and local_hour = $2`, today, h)
	b := &health.BriefingResponse{Date: today}
	facts := db.todayObservations(ctx, now, b)
	sig, err := db.GridDaySignals(ctx, today, today)
	if err != nil || len(sig) != 1 || sig[0].StressState != StressStateIndex {
		t.Fatal(err, sig)
	}
	byID := map[string]health.DailyInsightNarrativeFact{}
	for _, f := range facts {
		byID[f.ID] = f
	}
	wantLoad := fmt.Sprintf("is %d%% of a usual whole day", int(roundHalfAway(*sig[0].LoadPct)))
	wantStress := fmt.Sprintf("Daytime stress index by %02d:00 is 25 of 100: the share of %d rest hours", (h+1)%24, *sig[0].RestHours)
	if !strings.Contains(byID["today_activity_load"].Statement, wantLoad) || !strings.Contains(byID["today_stress"].Statement, wantStress) ||
		!strings.HasSuffix(byID["today_stress"].Statement, "No inference about emotions, exercise, rest or causes.") || byID["stress_coverage"].Domain != "stress" {
		t.Fatalf("facts: %+v", byID)
	}
	// The briefing's own grid day is used as is.
	other := sig[0]
	v := 70.0
	other.DayStress = &v
	b.DaySignals = &other
	for _, f := range db.todayObservations(ctx, now, b) {
		if f.ID == "today_stress" && !strings.Contains(f.Statement, " is 70 of 100") {
			t.Fatal(f.Statement)
		}
	}
}
