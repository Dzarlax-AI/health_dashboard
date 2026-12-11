package storage

import (
	"context"
	"slices"
	"testing"
)

// Formula 5: a missing awake row is a structural zero when deep+rem+core add up
// to sleep_total within 2% (the hourly cache drops zero-quantity sleep_awake
// rows), exactly as in formula 4. When the stages do not add up, awake is
// unknown: the efficiency factor is dropped for that night and the flag
// efficiency_unknown says so. A night with no total holds the bank
// (missing_sleep_input) instead of being imputed.
func TestEnergyBankSQLUnknownAwakeAndMissingNight(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	date := "2026-03-20"
	cfg := DefaultEnergyConfig()
	night := func(total, deep, rem float64, core, awake *float64) dailyInputs {
		return dailyInputs{SleepTotal: fp(total), SleepDeep: fp(deep), SleepRem: fp(rem),
			SleepCore: core, SleepAwake: awake, ActiveKcal: fp(500)}
	}
	// Today's night is the case under test; earlier nights are clean.
	run := func(asOf string, today dailyInputs) BankResult {
		t.Helper()
		m := map[string]dailyInputs{}
		for i := 0; i < energyWindowDays; i++ {
			m[subtractDays(asOf, energyWindowDays-1-i)] = night(8, 1.4, 1.8, fp(4.8), fp(0.3))
		}
		m[asOf] = today
		res, _, err := db.evaluateEnergyBankSQL(ctx, asOf, cfg, m, false)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	has := func(r BankResult, flag string) bool { return slices.Contains(r.Flags, flag) }

	// (a) stages (1.4+1.8+4.8=8.0) sum to total: awake nil is a recorded 0.
	nilAwake := run(date, night(8, 1.4, 1.8, fp(4.8), nil))
	zeroAwake := run(date, night(8, 1.4, 1.8, fp(4.8), fp(0)))
	if len(nilAwake.Flags) != 0 || nilAwake.State != "fresh" || nilAwake.Components["efficiency_used"] != 1 {
		t.Fatalf("structural zero: flags=%v state=%s efficiency_used=%v, want a complete night", nilAwake.Flags, nilAwake.State, nilAwake.Components["efficiency_used"])
	}
	if nilAwake.Bank != zeroAwake.Bank || !slices.Equal(nilAwake.Flags, zeroAwake.Flags) {
		t.Fatalf("missing awake with summing stages must equal awake=0: %d %v vs %d %v", nilAwake.Bank, nilAwake.Flags, zeroAwake.Bank, zeroAwake.Flags)
	}
	// 7.9/8 is 1.25% off: still within the 2% tolerance.
	if r := run(date, night(8, 1.4, 1.8, fp(4.7), nil)); len(r.Flags) != 0 {
		t.Fatalf("stages within 2%% of total must be a structural zero: %v", r.Flags)
	}
	// Stages that do not add up (7.5/8 is 6.25% off): awake stays unknown, no zero is invented.
	off := run(date, night(8, 1.4, 1.8, fp(4.3), nil))
	if !has(off, "efficiency_unknown") || has(off, "missing_sleep_input") || off.Components["efficiency_used"] != 0 {
		t.Fatalf("stages off by >2%% with no awake: flags=%v efficiency_used=%v", off.Flags, off.Components["efficiency_used"])
	}
	// A reported awake value is used as before.
	if r := run(date, night(8, 1.4, 1.8, fp(1), fp(2))); len(r.Flags) != 0 || r.Components["efficiency_used"] != 1 || r.Bank >= zeroAwake.Bank {
		t.Fatalf("recorded awake: bank=%d flags=%v", r.Bank, r.Flags)
	}

	// (b) no total at all: the bank holds. Same history, one day earlier, is the held value.
	held := run(date, dailyInputs{ActiveKcal: fp(500)})
	before := run(subtractDays(date, 1), night(8, 1.4, 1.8, fp(4.8), fp(0.3)))
	if !has(held, "missing_sleep_input") || has(held, "imputed_sleep") || held.TodayRestore != 0 || held.TodayDrain != 0 {
		t.Fatalf("missing night: %+v", held)
	}
	if _, ok := held.Components["sleep_quality"]; !ok && held.Components != nil && held.Components["sleep_need_h"] != 0 {
		t.Fatalf("a held night carries no sleep components: %v", held.Components)
	}
	if d := held.Bank - before.Bank; d < -1 || d > 1 {
		t.Fatalf("held bank %d must equal the previous bank %d", held.Bank, before.Bank)
	}
}

// Which nights count as measured under formula 5, by their flag.
func TestEnergyBankSQLSleepInputFlags(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	const date = "2026-03-20"
	cfg := DefaultEnergyConfig()
	cases := []struct {
		name string
		in   dailyInputs
		flag string // "" = complete
	}{
		{"complete", dailyInputs{SleepTotal: fp(8), SleepDeep: fp(1.4), SleepRem: fp(1.8), SleepAwake: fp(0.4)}, ""},
		{"awake unrecorded, stages sum to total (structural zero)", dailyInputs{SleepTotal: fp(8), SleepDeep: fp(1.4), SleepRem: fp(1.8), SleepCore: fp(4.8)}, ""},
		{"awake unrecorded, stages at the 2% edge", dailyInputs{SleepTotal: fp(10), SleepDeep: fp(2), SleepRem: fp(2), SleepCore: fp(5.8)}, ""},
		{"awake unrecorded, stages 3% off", dailyInputs{SleepTotal: fp(10), SleepDeep: fp(2), SleepRem: fp(2), SleepCore: fp(5.7)}, "efficiency_unknown"},
		{"awake unrecorded, no core", dailyInputs{SleepTotal: fp(8), SleepDeep: fp(1.4), SleepRem: fp(1.8)}, "efficiency_unknown"},
		{"coarse night", dailyInputs{SleepTotal: fp(8)}, "duration_only"},
		{"no total", dailyInputs{SleepDeep: fp(1)}, "missing_sleep_input"},
		{"zero total", dailyInputs{SleepTotal: fp(0)}, "missing_sleep_input"},
	}
	for _, c := range cases {
		m := map[string]dailyInputs{}
		for i := 0; i < energyWindowDays; i++ {
			m[subtractDays(date, energyWindowDays-1-i)] = dailyInputs{SleepTotal: fp(8), SleepDeep: fp(1.4), SleepRem: fp(1.8), SleepCore: fp(4.8), SleepAwake: fp(0.3), ActiveKcal: fp(500)}
		}
		c.in.ActiveKcal = fp(500)
		m[date] = c.in
		res, _, err := db.evaluateEnergyBankSQL(ctx, date, cfg, m, false)
		if err != nil {
			t.Fatal(err)
		}
		want := []string(nil)
		if c.flag != "" {
			want = []string{c.flag}
		}
		if !slices.Equal(res.Flags, want) {
			t.Errorf("%s: flags %v want %v", c.name, res.Flags, want)
		}
	}
}

// The day's sleep need is the latest sleep-goal archive row effective on or
// before that day, else the 7 h default, and travels in the packet.
func TestEnergyBankSQLSleepNeedFromGoalArchive(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO sleep_goal(effective_date,goal_hours,version,created_at,updated_at)
		VALUES ('2026-03-10',8,'t',now(),now()),('2026-03-18',6,'t',now(),now())`); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultEnergyConfig()
	need := func(date string) (float64, float64) {
		m := map[string]dailyInputs{}
		for i := 0; i < energyWindowDays; i++ {
			m[subtractDays(date, energyWindowDays-1-i)] = dailyInputs{SleepTotal: fp(6), SleepDeep: fp(1.2), SleepRem: fp(1.5), SleepAwake: fp(0.3), ActiveKcal: fp(500)}
		}
		res, _, err := db.evaluateEnergyBankSQL(ctx, date, cfg, m, false)
		if err != nil {
			t.Fatal(err)
		}
		return res.Components["sleep_need_h"], res.Components["sleep_quality"]
	}
	for date, want := range map[string]float64{"2026-03-09": 7, "2026-03-10": 8, "2026-03-17": 8, "2026-03-18": 6, "2026-03-25": 6} {
		if got, sq := need(date); got != want {
			t.Errorf("%s: sleep_need_h %v want %v (sq %v)", date, got, want, sq)
		}
	}
	// The daily_scores reader path carries the same needs.
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date,sleep_total,sleep_deep,sleep_rem,sleep_awake,calories)
		SELECT ('2026-03-12'::date-i)::text,6,1.2,1.5,0.3,500 FROM generate_series(0,20) i`); err != nil {
		t.Fatal(err)
	}
	res, err := db.ComputeBankForDate(ctx, "UTC", "2026-03-12")
	if err != nil || res.Components["sleep_need_h"] != 8 || res.FormulaVersion != DefaultEnergyConfig().FormulaVersion {
		t.Fatalf("daily_scores path: %+v, %v", res, err)
	}
}
