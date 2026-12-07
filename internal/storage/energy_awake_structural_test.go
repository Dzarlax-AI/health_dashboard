package storage

import (
	"context"
	"slices"
	"testing"
)

// A missing sleep_awake is a structural zero (hourly sleep_awake=0 rows are
// filtered by qty>0) only when the staged hours account for sleep_total within
// 2%: the Recovery Stability rule ok_awake_structural_zero. Otherwise the night
// is imputed exactly as before formula v4.
func TestEnergyBankSQLMissingAwakeStructuralZero(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	const date = "2026-03-20"
	cfg := DefaultEnergyConfig()
	night := func(total, deep, rem float64, core, awake *float64) dailyInputs {
		return dailyInputs{SleepTotal: fp(total), SleepDeep: fp(deep), SleepRem: fp(rem),
			SleepCore: core, SleepAwake: awake, ActiveKcal: fp(500)}
	}
	// Today's night is the case under test; earlier nights are clean.
	run := func(today dailyInputs) BankResult {
		t.Helper()
		m := map[string]dailyInputs{}
		for i := 0; i < energyWindowDays; i++ {
			m[subtractDays(date, energyWindowDays-1-i)] = night(8, 1.4, 1.8, fp(4.8), fp(0.3))
		}
		m[date] = today
		res, _, err := db.evaluateEnergyBankSQL(ctx, date, cfg, m, false)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	imputed := func(r BankResult) bool { return slices.Contains(r.Flags, "imputed_sleep") }

	// (a) stages (1.4+1.8+4.8=8.0) sum to total: awake nil == awake 0.
	nilAwake := run(night(8, 1.4, 1.8, fp(4.8), nil))
	zeroAwake := run(night(8, 1.4, 1.8, fp(4.8), fp(0)))
	if imputed(nilAwake) || nilAwake.State != "fresh" {
		t.Fatalf("clean staged night without awake: flags=%v state=%s, want not imputed", nilAwake.Flags, nilAwake.State)
	}
	if nilAwake.Bank != zeroAwake.Bank || !slices.Equal(nilAwake.Flags, zeroAwake.Flags) {
		t.Fatalf("missing awake must equal awake=0: %d %v vs %d %v", nilAwake.Bank, nilAwake.Flags, zeroAwake.Bank, zeroAwake.Flags)
	}
	// 7.9/8 is 1.25% off: still within the 2% tolerance.
	if imputed(run(night(8, 1.4, 1.8, fp(4.7), nil))) {
		t.Fatal("stages within 2% of total must be a structural zero")
	}
	// (b) stages off by more than 2% (7.5/8 is 6.25% off): awake stays unknown.
	if !imputed(run(night(8, 1.4, 1.8, fp(4.3), nil))) {
		t.Fatal("stages off by >2% with no awake must stay imputed")
	}
	// (c) coarse-only night (no stages at all): imputed.
	if !imputed(run(dailyInputs{SleepTotal: fp(8), ActiveKcal: fp(500)})) {
		t.Fatal("coarse-only night must stay imputed")
	}
	// Missing deep/rem remains a genuine gap even if core fills the total.
	if !imputed(run(dailyInputs{SleepTotal: fp(8), SleepCore: fp(8), ActiveKcal: fp(500)})) {
		t.Fatal("night without deep/rem must stay imputed")
	}
	// A reported awake value is unchanged by the staging check.
	if imputed(run(night(8, 1.4, 1.8, fp(1), fp(0.3)))) {
		t.Fatal("a reported awake value must not be imputed")
	}
}

// The structural-zero rule at its edges (the former table of the Go helper
// energyAwakeHours, now checked on the macro): a night is measured, not
// imputed, exactly when awake is reported or the stages account for the total
// within 2%.
func TestEnergyBankSQLStructuralZeroEdges(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	const date = "2026-03-20"
	cfg := DefaultEnergyConfig()
	cases := []struct {
		name string
		in   dailyInputs
		ok   bool
	}{
		{"staged equals total", dailyInputs{SleepTotal: fp(8), SleepDeep: fp(1.4), SleepRem: fp(1.8), SleepCore: fp(4.8)}, true},
		{"edge 2%", dailyInputs{SleepTotal: fp(10), SleepDeep: fp(2), SleepRem: fp(2), SleepCore: fp(5.8)}, true},
		{"off by 3%", dailyInputs{SleepTotal: fp(10), SleepDeep: fp(2), SleepRem: fp(2), SleepCore: fp(5.7)}, false},
		{"no stages", dailyInputs{SleepTotal: fp(8)}, false},
		{"reported awake", dailyInputs{SleepTotal: fp(8), SleepDeep: fp(1.4), SleepRem: fp(1.8), SleepAwake: fp(0.4)}, true},
		{"no total", dailyInputs{SleepDeep: fp(1)}, false},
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
		if measured := !slices.Contains(res.Flags, "imputed_sleep"); measured != c.ok {
			t.Errorf("%s: measured=%v want %v (flags %v)", c.name, measured, c.ok, res.Flags)
		}
	}
}
