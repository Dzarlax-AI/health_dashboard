package storage

import (
	"context"
	"slices"
	"testing"
)

// A night with sleep_total and stages but no sleep_awake row is a structural
// zero (hourly sleep_awake=0 rows are filtered by qty>0), not missing sleep.
// Same rule as Recovery Stability's ok_awake_structural_zero.
func TestEnergyBankSQLMissingAwakeIsStructuralZero(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	const date = "2026-03-20"
	cfg := DefaultEnergyConfig()
	build := func(awake *float64) map[string]dailyInputs {
		m := map[string]dailyInputs{}
		for i := 0; i < energyWindowDays; i++ {
			m[subtractDays(date, energyWindowDays-1-i)] = dailyInputs{
				SleepTotal: fp(8), SleepDeep: fp(1.4), SleepRem: fp(1.8), SleepAwake: awake,
				ActiveKcal: fp(500),
			}
		}
		return m
	}
	nilAwake, _, err := db.evaluateEnergyBankSQL(ctx, date, cfg, build(nil), false)
	if err != nil {
		t.Fatal(err)
	}
	zeroAwake, _, err := db.evaluateEnergyBankSQL(ctx, date, cfg, build(fp(0)), false)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(nilAwake.Flags, "imputed_sleep") || nilAwake.State != "fresh" {
		t.Fatalf("clean 8h night without awake row: flags=%v state=%s, want not imputed and fresh", nilAwake.Flags, nilAwake.State)
	}
	if nilAwake.Bank != zeroAwake.Bank || !slices.Equal(nilAwake.Flags, zeroAwake.Flags) {
		t.Fatalf("missing awake must equal awake=0: %d %v vs %d %v", nilAwake.Bank, nilAwake.Flags, zeroAwake.Bank, zeroAwake.Flags)
	}
	// Missing stages stay a genuine gap.
	partial := build(nil)
	d := partial[date]
	d.SleepDeep, d.SleepRem = nil, nil
	partial[date] = d
	got, _, err := db.evaluateEnergyBankSQL(ctx, date, cfg, partial, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got.Flags, "imputed_sleep") {
		t.Fatalf("missing stages must still be imputed, flags=%v", got.Flags)
	}
}
