package storage

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"health-receiver/internal/health"
)

func TestApplyGridBankSignals(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	i := func(v int) *int { return &v }
	legacy := func() *health.EnergyBank { return &health.EnergyBank{Strain: 11, Stress: 22} }
	for _, c := range []struct {
		name           string
		date           string
		valueDate      string
		sig            *health.DaySignals
		strain, stress int
	}{
		{"index", "2026-08-12", "", &health.DaySignals{Date: "2026-08-12", LoadPct: f(47.5), LoadF4: i(30), DayStress: f(37.5), RestHours: i(6), StressState: StressStateIndex}, 48, 22},
		{"load_f4 when no load_pct", "2026-08-12", "", &health.DaySignals{Date: "2026-08-12", LoadF4: i(30), StressState: StressStateAccruing}, 30, 22},
		{"preliminary keeps legacy stress", "2026-08-12", "", &health.DaySignals{Date: "2026-08-12", LoadPct: f(120.4), RestHours: i(2), StressState: StressStatePreliminary}, 120, 22},
		{"index without number keeps legacy", "2026-08-12", "", &health.DaySignals{Date: "2026-08-12", StressState: StressStateIndex}, 11, 22},
		{"other day keeps legacy", "2026-08-12", "", &health.DaySignals{Date: "2026-08-11", LoadPct: f(50), DayStress: f(40), StressState: StressStateIndex}, 11, 22},
		{"value date wins", "2026-08-12", "2026-08-11", &health.DaySignals{Date: "2026-08-11", LoadPct: f(50), DayStress: f(40), StressState: StressStateIndex}, 50, 22},
		{"no signals", "2026-08-12", "", nil, 11, 22},
	} {
		b := legacy()
		b.ValueDate = c.valueDate
		applyGridBankSignals(b, c.date, c.sig)
		if b.Strain != c.strain || b.Stress != c.stress {
			t.Errorf("%s: strain=%d stress=%d, want %d %d", c.name, b.Strain, b.Stress, c.strain, c.stress)
		}
	}
	applyGridBankSignals(nil, "2026-08-12", &health.DaySignals{Date: "2026-08-12"}) // no bank: no panic
}

// The briefing carries the grid day and shows its load and day stress in
// EnergyBank.Strain / Stress; everything the energy computation produced
// (bank, verdict, reason, components) stays as without the grid.
func TestBriefingDaySignalsFromGrid(t *testing.T) {
	defer withLegacyReadinessInputs()()
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const day = "2026-08-12"
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date,hrv_avg,sleep_total,sleep_deep,sleep_rem,sleep_awake)
		SELECT ($1::date-i)::text,42+i%3,7.5,1,1.5,0.2 FROM generate_series(0,29) i`, day); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source) VALUES('step_count',$1,'fixture')`, day+" 07:00:00"); err != nil {
		t.Fatal(err)
	}
	before, err := db.GetHealthBriefing("en")
	if err != nil {
		t.Fatal(err)
	}
	if before.EnergyBank == nil || before.DaySignals != nil {
		t.Fatalf("fixture: bank=%+v day_signals=%+v", before.EnergyBank, before.DaySignals)
	}

	// Rest hours 3 on the briefing day: no index, the legacy stress stays.
	gridDaily(t, db, day, nil, 61.6, nil, 3, []string{"stress_insufficient_rest_hours"})
	mid, err := db.GetHealthBriefing("en")
	if err != nil {
		t.Fatal(err)
	}
	if mid.DaySignals == nil || mid.DaySignals.Date != day || mid.DaySignals.StressState != StressStateInsufficient ||
		mid.EnergyBank.Strain != 62 || mid.EnergyBank.Stress != before.EnergyBank.Stress {
		t.Fatalf("insufficient day: signals=%+v bank strain=%d stress=%d (legacy stress %d)", mid.DaySignals, mid.EnergyBank.Strain, mid.EnergyBank.Stress, before.EnergyBank.Stress)
	}

	gridExec(t, db, `update grid_daily_composites set day_stress = 37.5, rest_hours = 8, flags = '{stress_elevated}' where date = $1`, day)
	after, err := db.GetHealthBriefing("en")
	if err != nil {
		t.Fatal(err)
	}
	sig := after.DaySignals
	if sig == nil || sig.Date != day || sig.StressState != StressStateIndex || !sig.StressElevated || sig.RestHours == nil || *sig.RestHours != 8 {
		t.Fatalf("day signals: %+v", sig)
	}
	if after.EnergyBank.Strain != 62 || after.EnergyBank.Stress != before.EnergyBank.Stress {
		t.Fatalf("presented strain/stress = %d/%d, want grid load 62 and night stress %d", after.EnergyBank.Strain, after.EnergyBank.Stress, before.EnergyBank.Stress)
	}
	// Nothing computed from the legacy inputs changes.
	b0, b1 := *before.EnergyBank, *after.EnergyBank
	if b0.Current != b1.Current || b0.Capacity != b1.Capacity || b0.DrainSoFar != b1.DrainSoFar ||
		b0.ActionVerdict != b1.ActionVerdict || b0.VerdictReason != b1.VerdictReason || !reflect.DeepEqual(b0.Components, b1.Components) {
		t.Fatalf("energy computation changed:\nbefore %+v\nafter  %+v", b0, b1)
	}
	if !reflect.DeepEqual(before.DailyDecision, after.DailyDecision) || !reflect.DeepEqual(before.TodayGuidance, after.TodayGuidance) {
		t.Fatal("decision or guidance changed with the presented values")
	}
	raw, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		DaySignals map[string]any `json:"day_signals"`
		EnergyBank struct {
			Strain int `json:"strain"`
			Stress int `json:"stress"`
		} `json:"energy_bank"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.DaySignals["date"] != day || wire.DaySignals["stress_state"] != "index" || wire.EnergyBank.Strain != 62 || wire.EnergyBank.Stress != before.EnergyBank.Stress {
		t.Fatalf("wire: %s", raw)
	}
}
