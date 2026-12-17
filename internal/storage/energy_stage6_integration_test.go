package storage

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// Science audit stage 6: Energy revision 6, bands formula 2, verdict formula 2, legacy formula 3.

const stage6Day = "2026-04-30"

// stage6Window is a stationary 21-day window: 7 h nights with full stages and recorded awake, the
// same active kcal every day.
func stage6Window(date string, kcal float64) map[string]dailyInputs {
	m := map[string]dailyInputs{}
	for i := 0; i < energyWindowDays; i++ {
		m[subtractDays(date, energyWindowDays-1-i)] = dailyInputs{
			SleepTotal: fp(7), SleepDeep: fp(1.2), SleepRem: fp(1.6), SleepCore: fp(4.2), SleepAwake: fp(0.3), ActiveKcal: fp(kcal)}
	}
	return m
}

func stage6Bank(t *testing.T, db *DB, date string, cfg EnergyConfig, m map[string]dailyInputs) BankResult {
	t.Helper()
	res, _, err := db.evaluateEnergyBankSQL(context.Background(), date, cfg, m, false)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func stage6Config(version int) EnergyConfig {
	cfg := DefaultEnergyConfig()
	cfg.FormulaVersion = version
	return cfg
}

// D-16: a night with little deep and REM sleep is not penalised by revision 6; revision 5 still is.
func TestEnergyV6NoStageFactor(t *testing.T) {
	db, done := testDB(t)
	defer done()
	m := stage6Window(stage6Day, 400)
	low := m[stage6Day]
	low.SleepDeep, low.SleepRem, low.SleepCore = fp(0.3), fp(0.5), fp(5.9)
	m[stage6Day] = low
	v5 := stage6Bank(t, db, stage6Day, stage6Config(5), m)
	v6 := stage6Bank(t, db, stage6Day, stage6Config(6), m)
	want := 1.0 * 7 / 7.3 // duration 7/7 h x efficiency 7/(7+0.3)
	if math.Abs(v6.Components["sleep_quality"]-want) > 1e-9 {
		t.Fatalf("v6 sleep quality %v, want duration x efficiency %v", v6.Components["sleep_quality"], want)
	}
	if v5.Components["sleep_quality"] >= want-0.01 {
		t.Fatalf("v5 should still apply the stage factor: %v", v5.Components["sleep_quality"])
	}
	if _, ok := v6.Components["morning_capacity"]; !ok {
		t.Fatalf("v6 components carry no morning_capacity: %v", v6.Components)
	}
	if _, ok := v5.Components["morning_capacity"]; ok {
		t.Fatalf("v5 components changed: %v", v5.Components)
	}
}

// load #8 and the availability gate: the target day's unknown kcal is pending, not a full-day
// average. Missing hours of the day can never lower the bank: any partial kcal of the day gives a
// bank at most the pending one, and the pending bank equals the morning capacity.
func TestEnergyV6MissingHoursNeverLowerTheBank(t *testing.T) {
	db, done := testDB(t)
	defer done()
	full := stage6Window(stage6Day, 600)
	pending := stage6Window(stage6Day, 600)
	today := pending[stage6Day]
	today.ActiveKcal = nil
	pending[stage6Day] = today

	v6 := stage6Bank(t, db, stage6Day, stage6Config(6), pending)
	if !slices.Contains(v6.Flags, "activity_pending") || slices.Contains(v6.Flags, "imputed_activity") || v6.TodayDrain != 0 {
		t.Fatalf("v6 pending day: %+v", v6)
	}
	if v6.State != "fresh" {
		t.Fatalf("a pending day is not a coverage gap: state %s", v6.State)
	}
	if math.Abs(float64(v6.Bank)-v6.Components["morning_capacity"]) > 0.5 {
		t.Fatalf("pending bank %d is not the morning capacity %v", v6.Bank, v6.Components["morning_capacity"])
	}
	if a, r := health.EnergyAvailability(v6.Flags); a != "preliminary" || r != "activity_pending" {
		t.Fatalf("availability %s/%s", a, r)
	}
	for _, kcal := range []float64{0.001, 50, 150, 300, 600} {
		partial := stage6Window(stage6Day, 600)
		d := partial[stage6Day]
		d.ActiveKcal = fp(kcal)
		partial[stage6Day] = d
		got := stage6Bank(t, db, stage6Day, stage6Config(6), partial)
		if got.Bank > v6.Bank {
			t.Fatalf("kcal %v: bank %d above the pending bank %d", kcal, got.Bank, v6.Bank)
		}
		if a, _ := health.EnergyAvailability(got.Flags); a != "final" {
			t.Fatalf("kcal %v: availability %s", kcal, a)
		}
	}
	// Revision 5 replays unchanged: it still imputes the average drain of earlier days.
	v5 := stage6Bank(t, db, stage6Day, stage6Config(5), pending)
	if !slices.Contains(v5.Flags, "imputed_activity") || v5.TodayDrain == 0 {
		t.Fatalf("v5 replay changed: %+v", v5)
	}
	if fullV6 := stage6Bank(t, db, stage6Day, stage6Config(6), full); fullV6.Bank > v6.Bank {
		t.Fatalf("full day bank %d above pending %d", fullV6.Bank, v6.Bank)
	}
}

func stage6InsertKcalHistory(t *testing.T, db *DB, date string, days int, kcal float64) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `DELETE FROM daily_scores`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO daily_scores(date,calories)
		SELECT ($1::date-i)::text,$3 FROM generate_series(1,$2) i`, date, days, kcal); err != nil {
		t.Fatal(err)
	}
}

// D-23: the default factor becomes 500 / usual_kcal (the 28th smallest measured active kcal of
// D-56..D-1; unknown, so the floor, with fewer than 28), clamped to [0.4, 2.0]; a configured
// non-default factor and revision 5 are unchanged.
func TestEnergyV6DrainNormalisation(t *testing.T) {
	db, done := testDB(t)
	defer done()
	m := stage6Window(stage6Day, 1000)
	cases := []struct {
		days    int
		kcal    float64
		version int
		factor  float64
		want    float64
	}{
		{56, 1000, 6, 1, 0.08 * 0.5},
		{56, 100, 6, 1, 0.08 * 2.0},   // clamp high
		{56, 2000, 6, 1, 0.08 * 0.4},  // clamp low
		{28, 800, 6, 1, 0.08 * 0.625}, // 28 measured days are enough
		{27, 300, 6, 1, 0.08 * 0.4},   // fewer: usual unknown, the floor (never more drain)
		{0, 300, 6, 1, 0.08 * 0.4},    // no measured day: the floor
		{56, 1000, 6, 1.3, 0.08 * 1.3},
		{56, 1000, 5, 1, 0.08},
	}
	for _, c := range cases {
		stage6InsertKcalHistory(t, db, stage6Day, c.days, c.kcal)
		cfg := stage6Config(c.version)
		cfg.AlphaFactor = c.factor
		got := stage6Bank(t, db, stage6Day, cfg, m)
		if math.Abs(got.AlphaUsed-c.want) > 1e-12 {
			t.Errorf("%+v: alpha %v, want %v", c, got.AlphaUsed, c.want)
		}
	}
	// Zero values and days before D-56 are not measurements: 20 zeroed recent days leave 36 days at
	// 1000, and older 50-kcal days do not enter the window.
	stage6InsertKcalHistory(t, db, stage6Day, 56, 1000)
	if _, err := db.pool.Exec(context.Background(), `UPDATE daily_scores SET calories=0 WHERE date>=($1::date-20)::text;
		INSERT INTO daily_scores(date,calories) SELECT ($1::date-i)::text,50 FROM generate_series(57,90) i`, stage6Day); err != nil {
		t.Fatal(err)
	}
	if got := stage6Bank(t, db, stage6Day, stage6Config(6), m); math.Abs(got.AlphaUsed-0.04) > 1e-12 {
		t.Fatalf("zeros or old days entered usual_kcal: alpha %v", got.AlphaUsed)
	}
}

// Rule 7 (CodeRabbit repro on #477): removing kcal measurements never raises the drain factor, for a
// non-constant history and any removal order. 3 x 600 + 4 x 1000 kcal over 7 days gave median 1000
// (factor 0.5); dropping one 1000 day gave median 800 and factor 0.625.
func TestEnergyV6DrainFactorNeverRisesWhenMeasurementsThin(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	m := stage6Window(stage6Day, 1000)
	factor := func() float64 {
		t.Helper()
		return stage6Bank(t, db, stage6Day, stage6Config(6), m).AlphaUsed
	}
	// The repro: a non-constant 7 -> 6 history, padded to a full window with the same mix.
	if _, err := db.pool.Exec(ctx, `DELETE FROM daily_scores;
		INSERT INTO daily_scores(date,calories) SELECT ($1::date-i)::text, case when i%7<3 then 600 else 1000 end
		FROM generate_series(1,56) i`, stage6Day); err != nil {
		t.Fatal(err)
	}
	prev := factor()
	if math.Abs(prev-0.08*0.5) > 1e-12 {
		t.Fatalf("full mixed window: alpha %v, want %v", prev, 0.08*0.5)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM daily_scores WHERE date=($1::date-4)::text`, stage6Day); err != nil {
		t.Fatal(err)
	}
	if got := factor(); got > prev+1e-12 {
		t.Fatalf("dropping one 1000-kcal day raised alpha %v -> %v", prev, got)
	}
	// Random non-constant histories thinned one measurement at a time to nothing.
	rng := rand.New(rand.NewSource(477))
	for seq := 0; seq < 4; seq++ {
		days := rng.Perm(56)
		if _, err := db.pool.Exec(ctx, `DELETE FROM daily_scores`); err != nil {
			t.Fatal(err)
		}
		for _, i := range days {
			if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date,calories) VALUES (($1::date-$2::int)::text,$3)`,
				stage6Day, i+1, 150+rng.Intn(1800)); err != nil {
				t.Fatal(err)
			}
		}
		prev = factor()
		for n, i := range days {
			if _, err := db.pool.Exec(ctx, `DELETE FROM daily_scores WHERE date=($1::date-$2::int)::text`, stage6Day, i+1); err != nil {
				t.Fatal(err)
			}
			got := factor()
			if got > prev+1e-12 {
				t.Fatalf("sequence %d, removal %d: alpha rose %v -> %v", seq, n+1, prev, got)
			}
			prev = got
		}
		if math.Abs(prev-0.08*0.4) > 1e-12 {
			t.Fatalf("empty history: alpha %v, want the floor", prev)
		}
	}
}

// Rule 7 for activity: an earlier day without activity data drains nothing (revision 6) instead of an
// imputed average, so it never lowers the carried bank; revision 5 replays its imputation.
func TestEnergyV6MissingEarlierActivityNeverLowersBank(t *testing.T) {
	db, done := testDB(t)
	defer done()
	full := stage6Bank(t, db, stage6Day, stage6Config(6), stage6Window(stage6Day, 600))
	for _, back := range []int{1, 2, 5} {
		m := stage6Window(stage6Day, 600)
		day := subtractDays(stage6Day, back)
		d := m[day]
		d.ActiveKcal = nil
		m[day] = d
		got := stage6Bank(t, db, stage6Day, stage6Config(6), m)
		if got.Components["morning_capacity"] < full.Components["morning_capacity"]-1e-9 || got.Bank < full.Bank || got.State != "fresh" {
			t.Fatalf("activity missing %d days back: %+v vs full %+v", back, got, full)
		}
	}
}

// Rule 7 (§5a): removing nights or days never lowers the Energy of a day whose night is measured
// and never adds an alarm. On a stationary series a held night carries the equilibrium bank, so
// the deterministic effect of a missing night is nil: every measured morning keeps the full-series
// morning capacity and verdict, and a day without its night is preliminary with the held value.
func TestEnergyV6ThinningRule7(t *testing.T) {
	db, done := testDB(t)
	defer done()
	cfg := stage6Config(6)
	stage6InsertKcalHistory(t, db, stage6Day, 90, 650)
	bands := health.DefaultMorningVerdictBands()
	verdict := func(mc float64) string {
		var v, r string
		var rebound bool
		if err := db.pool.QueryRow(context.Background(), guidanceV2SQL, nil, int(math.Round(mc)),
			[]float64{float64(bands.Rest), float64(bands.Recovery), float64(bands.PushHard)}, []string{}, "", "").Scan(&v, &r, &rebound); err != nil {
			t.Fatal(err)
		}
		return v
	}
	full := stage6Bank(t, db, stage6Day, cfg, stage6Window(stage6Day, 650))
	fullMC := full.Components["morning_capacity"]
	fullVerdict := verdict(fullMC)
	rng := rand.New(rand.NewSource(6))
	scenarios := map[string]func(i int) bool{
		"every other night": func(i int) bool { return i%2 == 1 },
		"weekends":          func(i int) bool { return i%7 == 5 || i%7 == 6 },
	}
	for k, share := range map[int]float64{0: 0.3, 1: 0.3, 2: 0.5, 3: 0.5, 4: 0.3, 5: 0.5} {
		drop := map[int]bool{}
		for i := 0; i < energyWindowDays; i++ {
			drop[i] = rng.Float64() < share
		}
		scenarios[fmt.Sprintf("random %.0f%% #%d", share*100, k)] = func(i int) bool { return drop[i] }
	}
	for name, removed := range scenarios {
		for _, alsoKcal := range []bool{false, true} {
			m := stage6Window(stage6Day, 650)
			for i := 0; i < energyWindowDays; i++ {
				if !removed(i) {
					continue
				}
				day := subtractDays(stage6Day, energyWindowDays-1-i)
				d := m[day]
				d.SleepTotal, d.SleepDeep, d.SleepRem, d.SleepCore, d.SleepAwake = nil, nil, nil, nil, nil
				if alsoKcal {
					d.ActiveKcal = nil
				}
				m[day] = d
			}
			got := stage6Bank(t, db, stage6Day, cfg, m)
			label := fmt.Sprintf("%s (kcal removed too: %v)", name, alsoKcal)
			if removed(energyWindowDays - 1) {
				if a, r := health.EnergyAvailability(got.Flags); a != "preliminary" || r != "night_pending" {
					t.Fatalf("%s: a day without its night is %s/%s", label, a, r)
				}
				if got.Display < full.Display-1 {
					t.Fatalf("%s: held bank %d below the full-series bank %d", label, got.Display, full.Display)
				}
				continue
			}
			if got.State == "stale" {
				t.Fatalf("%s: a measured morning is hidden as stale", label)
			}
			mc := got.Components["morning_capacity"]
			if mc < fullMC-1e-6 {
				t.Fatalf("%s: morning capacity %v below the full series %v", label, mc, fullMC)
			}
			if v := verdict(mc); v != fullVerdict {
				t.Fatalf("%s: verdict %s, full series %s", label, v, fullVerdict)
			}
			if a, _ := health.EnergyAvailability(got.Flags); a != "final" && !(alsoKcal && slices.Contains(got.Flags, "activity_pending")) {
				t.Fatalf("%s: availability %s with flags %v", label, a, got.Flags)
			}
		}
	}
}

func stage6InsertSnapshot(t *testing.T, db *DB, day string, hour int, bank, drain int, components string, flags []string) {
	const version = 6
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO energy_snapshots
		(ts_bucket,date,bank,drain_delta,restore_delta,formula_version,components,flags,computed_at)
		VALUES (($1||' 00:00:00+00')::timestamptz + make_interval(hours=>$2),$1,$3,$4,0,$5,$6::jsonb,$7,now())`,
		day, hour, bank, drain, version, components, flags); err != nil {
		t.Fatal(err)
	}
}

// D-14: bands formula 2 calibrate on morning capacity (the evaluated day excluded, the latest snapshot
// of a day, components.morning_capacity before bank + drain), with p10 / p30 / p70 and a degeneracy guard.
func TestEnergyBandsV2MorningCapacity(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	through := "2026-06-30"
	// 40 earlier days: morning capacities 60..99 (step 1). An evening snapshot of the same day has a low
	// bank and a large drain: the same morning capacity, so time of day cannot move the sample.
	for i := 0; i < 40; i++ {
		day := subtractDays(through, i+1)
		mc := 60 + i
		stage6InsertSnapshot(t, db, day, 8, mc-5, 5, fmt.Sprintf(`{"morning_capacity":%d}`, mc), []string{})
		stage6InsertSnapshot(t, db, day, 21, mc-50, 50, `{}`, []string{})
	}
	// The evaluated day and held or imputed days are not samples.
	stage6InsertSnapshot(t, db, through, 8, 0, 0, `{"morning_capacity":0}`, []string{})
	stage6InsertSnapshot(t, db, subtractDays(through, 41), 8, 0, 0, `{}`, []string{"missing_sleep_input"})
	b, err := db.ComputeUserVerdictBandsThrough(ctx, through)
	if err != nil {
		t.Fatal(err)
	}
	want := func(q float64) int { return int(math.Trunc(60 + q*39)) }
	if b.Formula != 2 || b.CalibrationMode != "personal_latest_formula" || b.UsedDays != 40 ||
		b.Rest != want(0.10) || b.Recovery != want(0.30) || b.PushHard != want(0.70) {
		t.Fatalf("bands %+v, want p10/p30/p70 = %d/%d/%d of 40 mornings", b, want(0.10), want(0.30), want(0.70))
	}
	// A degenerate distribution (push - rest < 10) is not used.
	if _, err := db.pool.Exec(ctx, `DELETE FROM energy_snapshots`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		stage6InsertSnapshot(t, db, subtractDays(through, i+1), 8, 80, 3, fmt.Sprintf(`{"morning_capacity":%d}`, 80+i%5), []string{})
	}
	if b, err = db.ComputeUserVerdictBandsThrough(ctx, through); err != nil {
		t.Fatal(err)
	}
	if b.CalibrationMode != "default_warmup" || b.Rest != 40 || b.Recovery != 70 || b.PushHard != 90 {
		t.Fatalf("degenerate bands used: %+v", b)
	}
	// Rule 7: one morning dropping out of 30 (personal -> provisional) never tightens the thresholds.
	if _, err := db.pool.Exec(ctx, `DELETE FROM energy_snapshots`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		mc := 85
		if i < 5 {
			mc = 35
		} else if i < 15 {
			mc = 55
		}
		stage6InsertSnapshot(t, db, subtractDays(through, i+1), 8, mc, 0, fmt.Sprintf(`{"morning_capacity":%d}`, mc), []string{})
	}
	full, err := db.ComputeUserVerdictBandsThrough(ctx, through)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM energy_snapshots WHERE date=$1`, subtractDays(through, 30)); err != nil {
		t.Fatal(err)
	}
	thin, err := db.ComputeUserVerdictBandsThrough(ctx, through)
	if err != nil {
		t.Fatal(err)
	}
	if thin.Rest > full.Rest || thin.Recovery > full.Recovery || thin.PushHard > full.PushHard || thin.UsedDays != 29 {
		t.Fatalf("30 -> 29 mornings tightened the bands: %+v -> %+v", full, thin)
	}
	// Formula 1 (Energy revision 5) is unchanged: the end-of-day bank scale.
	if _, err := db.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES('energy.formula_version','5')`); err != nil {
		t.Fatal(err)
	}
	if b, err = db.ComputeUserVerdictBandsThrough(ctx, through); err != nil || b.Formula != 1 {
		t.Fatalf("revision 5 bands: %+v %v", b, err)
	}
}

// D-14 / D-15: verdict formula 2 judges the morning capacity; a high HRV grants nothing, a low HRV alone
// does not lower the verdict; flag overrides and illness caps stay.
func TestEnergyGuidanceV2(t *testing.T) {
	db, done := testDB(t)
	defer done()
	run := func(hrvZ *float64, mc int, flags []string, confidence string) (string, string) {
		t.Helper()
		var v, r string
		var rebound bool
		if err := db.pool.QueryRow(context.Background(), guidanceV2SQL, hrvZ, mc, []float64{40, 70, 90}, flags, confidence, "").
			Scan(&v, &r, &rebound); err != nil {
			t.Fatal(err)
		}
		return v, r
	}
	z := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		z          *float64
		mc         int
		flags      []string
		confidence string
		verdict    string
	}{
		{nil, 95, nil, "", "moderate"},
		{z(2.5), 99, nil, "", "moderate"}, // D-15: no push_hard
		{z(-0.6), 95, nil, "", "moderate"},
		{z(-1.2), 95, nil, "", "moderate"},
		{nil, 70, nil, "", "active_recovery"},
		{nil, 40, nil, "", "rest"},
		{nil, 95, []string{"recovery_debt"}, "", "active_recovery"},
		{nil, 95, []string{"illness_signature"}, "", "rest"},
		{nil, 95, nil, "moderate", "active_recovery"},
		{nil, 95, nil, "high", "rest"},
	} {
		if v, r := run(c.z, c.mc, c.flags, c.confidence); v != c.verdict || r == "full_capacity" {
			t.Errorf("%+v: %s (%s), want %s", c, v, r, c.verdict)
		}
	}
	// The basis is the morning capacity: an evening bank of 20 after a 90 morning keeps the morning verdict.
	b := &health.EnergyBank{Current: 20, Capacity: 90, SnapshotComponents: map[string]float64{"morning_capacity": 90.4}}
	if got := energyMorningCapacity(b); got != 90 {
		t.Fatalf("morning basis %d", got)
	}
	resp := &health.BriefingResponse{EnergyBank: b}
	b.HRVZAbsent = true
	if err := db.applySnapshotGuidanceSQL(context.Background(), resp, health.DefaultMorningVerdictBands(), health.GetStrings("en")); err != nil {
		t.Fatal(err)
	}
	if b.ActionVerdict != "moderate" {
		t.Fatalf("evening bank changed the morning verdict: %s", b.ActionVerdict)
	}
}

// Legacy formula 3: available on the night basis (no 9-day daily arrays), verdict on the morning
// capacity (readiness), no push_hard, no acwr_spike; strain, stress and current as formula 2.
func TestEnergyLegacyFormula3(t *testing.T) {
	archive := legacyBankInputsSQL + "legacy as (" + dbtmetrics.EnergyLegacyFormula3SQL("selected") + ")"
	db, done := testDB(t)
	defer done()
	var golden struct{ Cases []legacyBankGoldenCase }
	goldenfix.Read(t, "energy_legacy_cases.json.gz", &golden)
	scan := func(query string, c legacyBankGoldenCase, hz, rz, rb any) (*legacyBankGolden, error) {
		var e health.EnergyBank
		var reason string
		var hrvZ, rhrBase *float64
		err := db.pool.QueryRow(context.Background(), query+" "+legacyBankSelectSQL,
			c.Readiness, c.HeadlineKey, c.Sleep, c.HRV, c.RHR, c.Steps, c.StepsUsual, c.Kcal, c.KcalUsual, hz, rz, rb).Scan(
			&e.Capacity, &e.Current, &e.DrainSoFar, &e.Strain, &e.Stress, &hrvZ, &rhrBase, &e.ActionVerdict, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if hrvZ != nil {
			e.HRVZRaw = *hrvZ
		}
		return &legacyBankGolden{e.Capacity, e.Current, e.DrainSoFar, e.Strain, e.Stress, e.HRVZRaw, e.ActionVerdict, reason}, nil
	}
	for _, c := range golden.Cases {
		hz, _ := legacyDayZ(c.HRV)
		rz, rb := legacyDayZ(c.RHR)
		f2, err := scan(legacyBankF2SQL, c, hz, rz, rb)
		if err != nil {
			t.Fatal(err)
		}
		f3, err := scan(archive, c, hz, rz, rb)
		if err != nil {
			t.Fatal(err)
		}
		basis := c.Readiness > 0 && len(c.Sleep) > 0 && c.Sleep[0] > 0
		if (f3 != nil) != basis {
			t.Fatalf("%s: formula 3 available=%v, night basis %v", c.Name, f3 != nil, basis)
		}
		if f3 == nil {
			continue
		}
		want := "moderate"
		switch {
		case hz <= -1 || c.Readiness <= 25:
			want = "rest"
		case hz <= -0.5 || c.Readiness <= 45:
			want = "active_recovery"
		}
		if f3.Verdict != want || f3.ReasonKey == "acwr_spike" || f3.ReasonKey == "full_capacity" {
			t.Fatalf("%s: formula 3 verdict %s (%s), want %s", c.Name, f3.Verdict, f3.ReasonKey, want)
		}
		if f2 != nil && (f2.Strain != f3.Strain || f2.Stress != f3.Stress || f2.Current != f3.Current || f2.Capacity != f3.Capacity) {
			t.Fatalf("%s: progress differs: f2 %+v f3 %+v", c.Name, f2, f3)
		}
	}
	// Night-series use: no daily HRV or RHR arrays at all, the night z decide the stress term.
	c := legacyBankGoldenCase{Readiness: 70, Sleep: []float64{7}, Steps: 5000, StepsUsual: 8000, Kcal: 300, KcalUsual: 500}
	got, err := scan(archive, c, -1.4, 0.2, 60.0)
	if err != nil || got == nil || got.Verdict != "rest" || got.ReasonKey != "high_stress" || got.Stress != 80 { // (0.2 + 1.4) / 2
		t.Fatalf("night-only legacy: %+v %v", got, err)
	}
	if got, err = scan(archive, c, nil, nil, nil); err != nil || got == nil || got.Stress != 0 || got.Verdict != "moderate" {
		t.Fatalf("absent night z: %+v %v", got, err)
	}
	for _, tc := range []struct {
		score   int
		verdict string
	}{{70, "moderate"}, {45, "active_recovery"}, {25, "rest"}} {
		c.Readiness = tc.score
		live, err := scan(legacyBankSQL, c, -1.4, 0.2, 60.0)
		if err != nil || live == nil || live.Verdict != tc.verdict || live.Stress != 80 || live.ReasonKey == "high_stress" {
			t.Fatalf("live fallback: %+v %v", live, err)
		}
	}
	if fmt.Sprint(energyLegacyFormulaVersion) != "4" || dbtmetrics.EnergyLegacyFormula3SQL("x") == "" {
		t.Fatal("legacy formula version")
	}
}

// Stage 6b: the verdict bands are read only when the grid has no verdict row
// for the day; a stored row carries its own bands.
func TestSnapshotGuidanceReadsBandsOnlyWithoutGridRow(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	const day = "2026-08-12"
	calls := 0
	bands := func() health.VerdictBands { calls++; return health.DefaultMorningVerdictBands() }
	guide := func() *health.EnergyBank {
		t.Helper()
		b := &health.EnergyBank{Current: 60, Capacity: 80, HRVZAbsent: true, SnapshotComponents: map[string]float64{"morning_capacity": 80}}
		if err := db.applySnapshotGuidanceLazy(ctx, &health.BriefingResponse{Date: day, EnergyBank: b}, bands, health.GetStrings("en")); err != nil {
			t.Fatal(err)
		}
		return b
	}
	if _, err := db.pool.Exec(ctx, `insert into grid_daily_verdict (date, verdict, reason, morning_capacity, band_mode,
		band_rest, band_recovery, band_push, band_used_days, rule_version, provisional, computed_at)
		values ($1, 'rest', 'low_capacity', 80, 'personal', 20, 40, 90, 60, 1, false, now())`, day); err != nil {
		t.Fatal(err)
	}
	if b := guide(); b.ActionVerdict != "rest" || calls != 0 {
		t.Fatalf("with a stored row: verdict %s, bands read %d times", b.ActionVerdict, calls)
	}
	if _, err := db.pool.Exec(ctx, `delete from grid_daily_verdict`); err != nil {
		t.Fatal(err)
	}
	guide()
	if calls != 1 {
		t.Fatalf("without a row the bands were read %d times, want 1", calls)
	}
}
