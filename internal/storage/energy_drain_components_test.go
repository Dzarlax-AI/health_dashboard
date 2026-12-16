package storage

import (
	"testing"
	"time"
)

func TestEnergyBankDrainComponentsPersist(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const date = "2026-03-20"
	cfg := DefaultEnergyConfig()
	cfg.FormulaVersion = 6
	cfg.Alpha, cfg.AlphaFactor, cfg.Beta = .08, 1.25, .8
	cfg.StressDrainEnabled = true
	days := map[string]dailyInputs{}
	for i := 0; i < energyWindowDays; i++ {
		days[subtractDays(date, i)] = dailyInputs{SleepTotal: fp(8), ActiveKcal: fp(100)}
	}
	for _, tc := range []struct {
		name            string
		kcal, load      *float64
		flag            string
		activity, heart *float64
	}{
		{"round_once", fp(102.5), fp(.3125), "", fp(10.25), fp(.25)},
		{"measured_zero", fp(0), fp(0), "", fp(0), fp(0)},
		{"unknown", fp(100), nil, "data_accruing", fp(10), nil},
		{"gated_zero", fp(100), fp(0), "stale_stress", fp(10), nil},
		{"warmup_measured", fp(100), fp(5), "calibration_warmup", fp(10), fp(4)},
		{"activity_pending", nil, fp(5), "", nil, nil},
		{"held", fp(100), fp(5), "", nil, nil},
		{"disabled", fp(100), fp(5), "", fp(10), nil},
		{"legacy", fp(100), fp(5), "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg
			input := dailyInputs{SleepTotal: fp(8), ActiveKcal: tc.kcal, SustainedHRLoad: tc.load}
			if tc.flag != "" {
				input.StressFlags = []string{tc.flag}
			}
			enabled := fp(1)
			switch tc.name {
			case "held":
				input.SleepTotal = nil
			case "disabled":
				c.StressDrainEnabled = false
				enabled = fp(0)
			case "legacy":
				c.FormulaVersion = 5
				enabled = nil
			}
			days[date] = input
			res, tr, err := db.evaluateEnergyBankSQL(ctx, date, c, days, false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "round_once" && (tr.beforeClamp != 89.5 || res.Bank != 90 || res.TodayDrain != 11) {
				t.Fatalf("result=%+v trace=%+v", res, tr)
			}
			if err := db.UpsertEnergySnapshotAt(ctx, "UTC", time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC), res); err != nil {
				t.Fatal(err)
			}
			snap, err := db.GetLatestEnergySnapshotForDate(ctx, date)
			if err != nil || snap == nil {
				t.Fatalf("read snapshot %v: %v", snap, err)
			}
			for key, want := range map[string]*float64{"drain_activity": tc.activity, "drain_heart": tc.heart, "drain_heart_enabled": enabled} {
				value, ok := snap.Components[key]
				if ok != (want != nil) || ok && value != *want {
					t.Errorf("unexpected %s in stored components %v", key, snap.Components)
				}
			}
		})
	}
}
