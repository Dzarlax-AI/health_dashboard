package storage

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// The energy_legacy_v1 macro (the daily fallback bank) against results pinned
// from the former Go fallback (computeLegacyEnergyBank with its strain,
// autonomic-stress and verdict helpers). energy_legacy_cases.json.gz holds the
// named cases of the former parity and invariant tests plus 300 seeded random
// cases, every input and result, generated once before the Go code was deleted.
type legacyBankGolden struct {
	Capacity   int     `json:"capacity"`
	Current    int     `json:"current"`
	DrainSoFar int     `json:"drain_so_far"`
	Strain     int     `json:"strain"`
	Stress     int     `json:"stress"`
	HRVZRaw    float64 `json:"hrv_z_raw"`
	Verdict    string  `json:"verdict"`
	ReasonKey  string  `json:"reason_key"`
}

type legacyBankGoldenCase struct {
	Name        string            `json:"name"`
	Readiness   int               `json:"readiness"`
	HeadlineKey string            `json:"headline_key"`
	HRV         []float64         `json:"hrv"`
	RHR         []float64         `json:"rhr"`
	Sleep       []float64         `json:"sleep"`
	Steps       float64           `json:"steps"`
	StepsUsual  float64           `json:"steps_usual"`
	Kcal        float64           `json:"kcal"`
	KcalUsual   float64           `json:"kcal_usual"`
	Want        *legacyBankGolden `json:"want"`
}

// legacyBankF2SQL is the formula 2 evaluator (energy_legacy_v1) with the briefing's input relation:
// formula 2 receipts replay through it unchanged, so the golden keeps pinning it.
var legacyBankF2SQL = `with selected as (select ''::text as profile, ''::text as capture_id,
	$1::integer as readiness,$2::text as headline,$3::float8[] as sleep,$4::float8[] as hrv,$5::float8[] as rhr,
	$6::float8 as steps,$7::float8 as usual_steps,$8::float8 as kcal,$9::float8 as usual_kcal,
	$10::float8 as hrv_z_in,$11::float8 as rhr_z_in,$12::float8 as rhr_base_in),
legacy as (` + dbtmetrics.EnergyLegacySQL("selected") + `)
`

// legacyBankMacro runs the formula 2 query (the briefing's before stage 6) for the daily
// fallback; nil means no bank.
func (db *DB) legacyBankMacro(t *testing.T, c legacyBankGoldenCase) *legacyBankGolden {
	t.Helper()
	var e health.EnergyBank
	var reason string
	var hrvZ, rhrBase *float64
	// The golden pins the verdict arithmetic; the z inputs are the former day-series z (days 8.. of the
	// daily arrays), now computed here because the macro takes them as inputs (stage 4.C).
	hz, _ := legacyDayZ(c.HRV)
	rz, rb := legacyDayZ(c.RHR)
	err := db.pool.QueryRow(context.Background(), legacyBankF2SQL+" "+legacyBankSelectSQL,
		c.Readiness, c.HeadlineKey, c.Sleep, c.HRV, c.RHR, c.Steps, c.StepsUsual, c.Kcal, c.KcalUsual, hz, rz, rb).Scan(
		&e.Capacity, &e.Current, &e.DrainSoFar, &e.Strain, &e.Stress, &hrvZ, &rhrBase, &e.ActionVerdict, &reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("%s: %v", c.Name, err)
	}
	if hrvZ != nil {
		e.HRVZRaw = *hrvZ
	}
	return &legacyBankGolden{e.Capacity, e.Current, e.DrainSoFar, e.Strain, e.Stress, e.HRVZRaw, e.ActionVerdict, reason}
}

// legacyDayZ is the former day-series z: arr[0] against the mean and population SD of arr[7:]; 0 when the SD
// is below 1e-9, and 0 for both when there are no samples (the former macro's coalesce).
func legacyDayZ(arr []float64) (z float64, mean float64) {
	if len(arr) <= 7 {
		return 0, 0
	}
	base := arr[7:]
	for _, v := range base {
		mean += v
	}
	mean /= float64(len(base))
	ss := 0.0
	for _, v := range base {
		ss += (v - mean) * (v - mean)
	}
	sd := math.Sqrt(ss / float64(len(base)))
	if sd < 1e-9 {
		return 0, mean
	}
	return (arr[0] - mean) / sd, mean
}

func TestEnergyLegacyMacroMatchesGolden(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var golden struct{ Cases []legacyBankGoldenCase }
	goldenfix.Read(t, "energy_legacy_cases.json.gz", &golden)
	if len(golden.Cases) < 300 {
		t.Fatalf("fixture holds %d cases", len(golden.Cases))
	}
	byName := map[string]*legacyBankGolden{}
	verdicts := map[string]int{}
	withBank := 0
	for _, c := range golden.Cases {
		gotAll := db.legacyBankMacro(t, c)
		if (gotAll == nil) != (c.Want == nil) {
			t.Fatalf("%s: macro bank %+v, golden %+v", c.Name, gotAll, c.Want)
		}
		if gotAll != nil {
			withBank++
			verdicts[gotAll.Verdict]++
		}
		if d := goldenfix.Diff(gotAll, c.Want); d != "" {
			t.Fatalf("%s: macro differs from golden: %s\n got    %+v\n golden %+v", c.Name, d, gotAll, c.Want)
		}
		byName[c.Name] = gotAll
	}
	for _, v := range []string{"rest", "active_recovery", "moderate", "push_hard"} {
		if verdicts[v] == 0 {
			t.Errorf("no case ends in %s: %v", v, verdicts)
		}
	}

	// Missing baseline data withholds the bank; a missing resting heart rate
	// withholds only the fallback.
	for _, name := range []string{"missing inputs: empty", "missing inputs: zero sleep today", "missing inputs: no resting heart rate", "legacy missing-rhr"} {
		if byName[name] != nil {
			t.Errorf("%s: bank %+v, want none", name, byName[name])
		}
	}
	// Strain is 0 without baselines and clamps at 100.
	if b := byName["strain: no baselines"]; b == nil || b.Strain != 0 {
		t.Errorf("strain without baselines: %+v", b)
	}
	if b := byName["strain: high ratios clamp"]; b == nil || b.Strain != 100 {
		t.Errorf("strain with high ratios: %+v", b)
	}
	// Autonomic stress stays in [0, 100] and is positive, with a negative HRV z, for a loaded morning.
	if b := byName["autonomic: neutral"]; b == nil || b.Stress < 0 || b.Stress > 100 {
		t.Errorf("neutral autonomic stress: %+v", b)
	}
	if b := byName["autonomic: loaded"]; b == nil || b.Stress <= 0 || b.Stress > 100 || b.HRVZRaw >= 0 {
		t.Errorf("loaded autonomic stress: %+v", b)
	}
	// A stress headline vetoes the single-metric push_hard green light.
	if b := byName["stress headline vetoes push_hard"]; b == nil || b.Verdict == "push_hard" {
		t.Errorf("stress headline must veto push_hard: %+v", b)
	}
	if b := byName["stress headline absent keeps push_hard"]; b == nil || b.Verdict != "push_hard" {
		t.Errorf("without the headline the verdict must be push_hard: %+v", b)
	}
	// active_recovery from a raised resting heart rate alone must not claim low HRV.
	b := byName["reason: stress from resting heart rate only"]
	if b == nil || b.Verdict != "active_recovery" || b.Stress < 50 {
		t.Fatalf("reason fixture: %+v", b)
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		reason := energyReasonText(health.GetStrings(lang), b.ReasonKey, b.HRVZRaw, b.Stress, b.Strain)
		assertReasonAvoids(t, lang, reason, []string{"hrv", "вср", "вариабельн", "varijabiln", "activit", "активност", "aktivnost"})
	}
}

// Formula 1 receipts keep their own evaluator (energy_legacy_v1_f1: baselines computed from the daily arrays,
// the capture schema of fixtures/energy_capture.sql). It must reproduce the same pinned results as before
// stage 4.C, from the raw arrays alone.
func TestEnergyLegacyFormula1MacroMatchesGolden(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var golden struct{ Cases []legacyBankGoldenCase }
	goldenfix.Read(t, "energy_legacy_cases.json.gz", &golden)
	if len(golden.Cases) < 300 {
		t.Fatalf("fixture holds %d cases", len(golden.Cases))
	}
	query := `with selected as (select ''::text as profile, ''::text as capture_id,
	$1::integer as readiness,$2::text as headline,$3::float8[] as sleep,$4::float8[] as hrv,$5::float8[] as rhr,
	$6::float8 as steps,$7::float8 as usual_steps,$8::float8 as kcal,$9::float8 as usual_kcal),
legacy as (` + dbtmetrics.EnergyLegacyFormula1SQL("selected") + `)
` + legacyBankSelectSQL
	for _, c := range golden.Cases {
		var e health.EnergyBank
		var reason string
		var hrvZ, rhrBase *float64
		err := db.pool.QueryRow(context.Background(), query,
			c.Readiness, c.HeadlineKey, c.Sleep, c.HRV, c.RHR, c.Steps, c.StepsUsual, c.Kcal, c.KcalUsual).Scan(
			&e.Capacity, &e.Current, &e.DrainSoFar, &e.Strain, &e.Stress, &hrvZ, &rhrBase, &e.ActionVerdict, &reason)
		var got *legacyBankGolden
		if err == nil {
			if hrvZ != nil {
				e.HRVZRaw = *hrvZ
			}
			got = &legacyBankGolden{e.Capacity, e.Current, e.DrainSoFar, e.Strain, e.Stress, e.HRVZRaw, e.ActionVerdict, reason}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if (got == nil) != (c.Want == nil) {
			t.Fatalf("%s: formula 1 bank %+v, golden %+v", c.Name, got, c.Want)
		}
		if d := goldenfix.Diff(got, c.Want); d != "" {
			t.Fatalf("%s: formula 1 macro differs from golden: %s", c.Name, d)
		}
	}
}
