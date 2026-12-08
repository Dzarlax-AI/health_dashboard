package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// energyBandsMinPoints is the minimum number of distinct eligible local dates
// required before personal percentile bands replace the cold-start
// defaults. Below this the percentile estimates are too noisy to
// produce stable verdict assignments — a single outlier day shifts a
// quartile by 10+ points on N=15, and that flapping is worse UX than
// running on slightly-off defaults.
//
// 30 days chosen as the inflection point where bootstrap-derived
// confidence intervals on the p20/p50/p80 estimates tighten to ±3
// (acceptable: a verdict band moving ±3 doesn't flip many days
// between buckets). Below ~20 the CI widens to ±8, well into the
// flapping regime.
const energyBandsMinPoints = 30

// energyBandsProvisionalMinPoints is the lower confidence gate for an
// explicitly marked warmup mode. It exists only to avoid overly
// permissive cold-start defaults for tenants with enough compatible
// history to be directionally useful, but not enough for mature
// personal calibration.
const energyBandsProvisionalMinPoints = 20

// energyBandsWindowDays is the rolling window over which percentiles
// are computed. 180 days balances two concerns: long enough to span
// seasonal variation in activity (winter sedentary, summer active),
// short enough that thresholds reflect the user's *current* fitness
// rather than what they could do a year ago.
const energyBandsWindowDays = 180

func TestComputeUserVerdictBands_UsesOneLatestEligibleRowPerDate(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	ctx := context.Background()
	rows := make([]energySnapshotSeed, 0, energyBandsMinPoints*2)
	for i := 0; i < energyBandsMinPoints; i++ {
		date := bandTestDate(i)
		rows = append(rows,
			energySnapshot(date, 8, 100, 2, nil),
			energySnapshot(date, 20, i, 2, nil),
		)
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(ctx)
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "personal_latest_formula" {
		t.Fatalf("CalibrationMode = %q, want personal_latest_formula", bands.CalibrationMode)
	}
	if bands.NDataPoints != energyBandsMinPoints || bands.UsedDays != energyBandsMinPoints {
		t.Fatalf("counts = n:%d used:%d, want %d distinct days", bands.NDataPoints, bands.UsedDays, energyBandsMinPoints)
	}
	if bands.Rest != 5 || bands.Recovery != 14 || bands.PushHard != 23 {
		t.Fatalf("bands = %+v, want p20/p50/p80 from day-level banks 0..29", bands)
	}
}

func TestComputeUserVerdictBandsThroughExcludesFutureSnapshots(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	throughDate := bandTestDate(40)
	rows := make([]energySnapshotSeed, 0, energyBandsMinPoints*2)
	for i := 0; i < energyBandsMinPoints; i++ {
		rows = append(rows, energySnapshot(bandTestDate(40+i), 20, i, 2, nil))
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 80+i%20, 2, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBandsThrough(context.Background(), throughDate)
	if err != nil {
		t.Fatalf("ComputeUserVerdictBandsThrough: %v", err)
	}
	if bands.UsedDays != energyBandsMinPoints || bands.Rest != 5 || bands.Recovery != 14 || bands.PushHard != 23 {
		t.Fatalf("historical bands = %+v, want pre-cutoff sample only", bands)
	}
}

func TestComputeUserVerdictBands_ExcludesFlaggedRowsBeforeSelectingLatest(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := []energySnapshotSeed{
		energySnapshot(bandTestDate(0), 8, 0, 2, nil),
		energySnapshot(bandTestDate(0), 20, 100, 2, []string{"imputed_sleep"}),
	}
	for i := 1; i < energyBandsMinPoints; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, i, 2, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "personal_latest_formula" {
		t.Fatalf("CalibrationMode = %q, want personal_latest_formula", bands.CalibrationMode)
	}
	if bands.NDataPoints != energyBandsMinPoints {
		t.Fatalf("NDataPoints = %d, want flagged latest row excluded before per-date selection", bands.NDataPoints)
	}
	if bands.Rest != 5 {
		t.Fatalf("Rest = %d, want day-level p20 to include earlier eligible bank=0 row", bands.Rest)
	}
}

func TestComputeUserVerdictBands_UsesLatestFormulaWhenMature(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, 70)
	for i := 0; i < energyBandsMinPoints; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	for i := 30; i < 70; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, i-30, 1, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "personal_latest_formula" {
		t.Fatalf("CalibrationMode = %q, want personal_latest_formula", bands.CalibrationMode)
	}
	if bands.UsedDays != 30 || bands.LatestFormulaDays != 30 || bands.CompatibleFormulaDays != 70 {
		t.Fatalf("counts = used:%d latest:%d compatible:%d, want 30/30/70", bands.UsedDays, bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
	if bands.Rest < 70 {
		t.Fatalf("Rest = %d, latest-formula bands should ignore lower compatible v1 history", bands.Rest)
	}
}

func TestComputeUserVerdictBands_UsesCompatibleFormulaWarmup(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, 35)
	for i := 0; i < 10; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	for i := 10; i < 35; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, i-10, 1, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "personal_mixed_formula_warmup" {
		t.Fatalf("CalibrationMode = %q, want personal_mixed_formula_warmup", bands.CalibrationMode)
	}
	if bands.UsedDays != 35 || bands.NDataPoints != 35 || bands.LatestFormulaDays != 10 || bands.CompatibleFormulaDays != 35 {
		t.Fatalf("counts = n:%d used:%d latest:%d compatible:%d, want 35/35/10/35",
			bands.NDataPoints, bands.UsedDays, bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

// Formula v4 differs from v3 only for nights with total+deep+rem and no awake
// row, so v3 snapshots stay compatible and personal bands do not re-warm.
func TestComputeUserVerdictBands_V3SnapshotsCompatibleWithV4(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"energy.formula_version": "4"}); err != nil {
		t.Fatal(err)
	}
	rows := make([]energySnapshotSeed, 0, 35)
	for i := 0; i < 5; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 4, nil))
	}
	for i := 5; i < 35; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 30+i, 3, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "personal_mixed_formula_warmup" {
		t.Fatalf("CalibrationMode = %q, want personal_mixed_formula_warmup", bands.CalibrationMode)
	}
	if bands.UsedDays != 35 || bands.LatestFormulaDays != 5 || bands.CompatibleFormulaDays != 35 {
		t.Fatalf("counts used:%d latest:%d compatible:%d, want 35/5/35", bands.UsedDays, bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

// Formula v5 keeps the 0-100 scale and the drain terms of v4 (it changes the
// duration denominator, unrecorded awake and held nights), so v3 and v4
// snapshots serve as the warm-up history until 30 v5 days exist. Held nights
// (missing_sleep_input) are never samples.
func TestComputeUserVerdictBands_V4SnapshotsCompatibleWithV5(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"energy.formula_version": "5"}); err != nil {
		t.Fatal(err)
	}
	rows := make([]energySnapshotSeed, 0, 40)
	for i := 0; i < 5; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 5, nil))
	}
	rows = append(rows, energySnapshot(bandTestDate(5), 20, 90, 5, []string{"missing_sleep_input"}))
	for i := 6; i < 26; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 30+i, 4, nil))
	}
	for i := 26; i < 36; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 30+i, 3, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "personal_mixed_formula_warmup" {
		t.Fatalf("CalibrationMode = %q, want personal_mixed_formula_warmup", bands.CalibrationMode)
	}
	if bands.UsedDays != 35 || bands.LatestFormulaDays != 5 || bands.CompatibleFormulaDays != 35 {
		t.Fatalf("counts used:%d latest:%d compatible:%d, want 35/5/35", bands.UsedDays, bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_CountsOneDateAcrossCompatibleFormulas(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, 40)
	for i := 0; i < 15; i++ {
		date := bandTestDate(i)
		rows = append(rows,
			energySnapshot(date, 8, i, 1, nil),
			energySnapshot(date, 20, 70+i, 2, nil),
		)
	}
	for i := 15; i < 25; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, i, 1, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "provisional_compatible_formula_warmup" {
		t.Fatalf("CalibrationMode = %q, want provisional_compatible_formula_warmup because compatible sample has 25 dates", bands.CalibrationMode)
	}
	if bands.NDataPoints != 25 || bands.UsedDays != 25 {
		t.Fatalf("provisional counts = n:%d used:%d, want 25/25", bands.NDataPoints, bands.UsedDays)
	}
	if bands.LatestFormulaDays != 15 || bands.CompatibleFormulaDays != 25 {
		t.Fatalf("diagnostic counts = latest:%d compatible:%d, want 15/25", bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_ProvisionalDoesNotActivateAt19CompatibleDays(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, energyBandsProvisionalMinPoints-1)
	for i := 0; i < energyBandsProvisionalMinPoints-1; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "default_warmup" {
		t.Fatalf("CalibrationMode = %q, want default_warmup below provisional threshold", bands.CalibrationMode)
	}
	if bands.NDataPoints != 0 || bands.UsedDays != 0 {
		t.Fatalf("default warmup counts = n:%d used:%d, want 0/0", bands.NDataPoints, bands.UsedDays)
	}
	if bands.CompatibleFormulaDays != energyBandsProvisionalMinPoints-1 {
		t.Fatalf("CompatibleFormulaDays = %d, want %d", bands.CompatibleFormulaDays, energyBandsProvisionalMinPoints-1)
	}
}

func TestComputeUserVerdictBands_UsesProvisionalCompatibleWarmupAt20Days(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, energyBandsProvisionalMinPoints)
	for i := 0; i < 10; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	for i := 10; i < energyBandsProvisionalMinPoints; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 40+i, 1, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "provisional_compatible_formula_warmup" {
		t.Fatalf("CalibrationMode = %q, want provisional_compatible_formula_warmup", bands.CalibrationMode)
	}
	if bands.UsedDays != energyBandsProvisionalMinPoints || bands.NDataPoints != energyBandsProvisionalMinPoints ||
		bands.LatestFormulaDays != 10 || bands.CompatibleFormulaDays != energyBandsProvisionalMinPoints {
		t.Fatalf("counts = n:%d used:%d latest:%d compatible:%d, want 20/20/10/20",
			bands.NDataPoints, bands.UsedDays, bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_ProvisionalClampsAllBoundariesToDefaults(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, energyBandsProvisionalMinPoints)
	for i := 0; i < energyBandsProvisionalMinPoints; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, i, 2, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	defaults := health.DefaultV2VerdictBands()
	if bands.CalibrationMode != "provisional_compatible_formula_warmup" {
		t.Fatalf("CalibrationMode = %q, want provisional_compatible_formula_warmup", bands.CalibrationMode)
	}
	if bands.Rest != defaults.Rest || bands.Recovery != defaults.Recovery || bands.PushHard != defaults.PushHard {
		t.Fatalf("bands = %+v, want component-wise clamp to defaults %+v", bands, defaults)
	}
}

func TestComputeUserVerdictBands_ProvisionalFallsBackWhenClampBreaksMonotonicity(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()
	rows := make([]energySnapshotSeed, energyBandsProvisionalMinPoints)
	for i := range rows {
		rows[i] = energySnapshot(bandTestDate(i), 20, 80, 2, nil)
	}
	insertEnergySnapshots(t, db, rows...)
	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil || bands.CalibrationMode != "default_warmup" || bands.CompatibleFormulaDays != len(rows) {
		t.Fatalf("non-strict provisional thresholds: bands=%+v err=%v", bands, err)
	}
}

func TestComputeUserVerdictBands_MatureCompatibleStillWinsAt30Days(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, energyBandsMinPoints)
	for i := 0; i < 10; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	for i := 10; i < energyBandsMinPoints; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 40+i, 1, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "personal_mixed_formula_warmup" {
		t.Fatalf("CalibrationMode = %q, want mature compatible warmup at 30 compatible days", bands.CalibrationMode)
	}
}

func TestComputeUserVerdictBands_ProvisionalUsesConfiguredWindowOnly(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, energyBandsProvisionalMinPoints)
	for i := 0; i < energyBandsProvisionalMinPoints-1; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	oldDate := time.Now().AddDate(0, 0, -(energyBandsWindowDays + 5)).Format("2006-01-02")
	rows = append(rows, energySnapshot(oldDate, 20, 100, 2, nil))
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "default_warmup" {
		t.Fatalf("CalibrationMode = %q, want old row outside 180d window ignored", bands.CalibrationMode)
	}
	if bands.CompatibleFormulaDays != energyBandsProvisionalMinPoints-1 {
		t.Fatalf("CompatibleFormulaDays = %d, want old row outside window ignored", bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_UnknownFormulaExcludedFromWarmup(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, 35)
	for i := 0; i < 10; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	for i := 10; i < 35; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, i-10, 9, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "default_warmup" {
		t.Fatalf("CalibrationMode = %q, want default_warmup", bands.CalibrationMode)
	}
	if bands.CompatibleFormulaDays != 10 {
		t.Fatalf("CompatibleFormulaDays = %d, want only current formula dates", bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_UnknownFormulaExcludedFromProvisionalWarmup(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, energyBandsProvisionalMinPoints)
	for i := 0; i < 10; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	for i := 10; i < energyBandsProvisionalMinPoints; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 40+i, 9, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "default_warmup" {
		t.Fatalf("CalibrationMode = %q, want default_warmup", bands.CalibrationMode)
	}
	if bands.CompatibleFormulaDays != 10 {
		t.Fatalf("CompatibleFormulaDays = %d, want unknown formula excluded", bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_StressDrainDisablesV1Compatibility(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"energy.stress_drain_enabled": "true"}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	rows := make([]energySnapshotSeed, 0, 35)
	for i := 0; i < 10; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	for i := 10; i < 35; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, i-10, 1, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "default_warmup" {
		t.Fatalf("CalibrationMode = %q, want default_warmup when stress drain makes v1 incompatible", bands.CalibrationMode)
	}
	if bands.LatestFormulaDays != 10 || bands.CompatibleFormulaDays != 10 {
		t.Fatalf("counts = latest:%d compatible:%d, want 10/10", bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_StressDrainIgnoresPreToggleV2Rows(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	beforeToggle := time.Now().Add(-2 * time.Hour)
	rows := make([]energySnapshotSeed, 0, energyBandsMinPoints)
	for i := 0; i < energyBandsMinPoints; i++ {
		rows = append(rows, energySnapshotAt(bandTestDate(i), 20, 70+i, 2, nil, beforeToggle))
	}
	insertEnergySnapshots(t, db, rows...)
	if err := db.SaveSettings(map[string]string{"energy.stress_drain_enabled": "true"}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "default_warmup" {
		t.Fatalf("CalibrationMode = %q, want default_warmup until post-toggle v2 dates accumulate", bands.CalibrationMode)
	}
	if bands.LatestFormulaDays != 0 || bands.CompatibleFormulaDays != 0 {
		t.Fatalf("counts = latest:%d compatible:%d, want 0/0 after excluding pre-toggle rows", bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_AlphaChangeDisablesV1Compatibility(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"energy.alpha_factor": "1.2"}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	rows := make([]energySnapshotSeed, 0, 35)
	for i := 0; i < 10; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 2, nil))
	}
	for i := 10; i < 35; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, i-10, 1, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "default_warmup" {
		t.Fatalf("CalibrationMode = %q, want default_warmup when effective alpha changes", bands.CalibrationMode)
	}
	if bands.LatestFormulaDays != 10 || bands.CompatibleFormulaDays != 10 {
		t.Fatalf("counts = latest:%d compatible:%d, want 10/10", bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

func TestComputeUserVerdictBands_ClampsDisplayBankBeforePercentiles(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()

	rows := make([]energySnapshotSeed, 0, energyBandsMinPoints)
	for i := 0; i < energyBandsMinPoints; i++ {
		bank := i - 20
		rows = append(rows, energySnapshot(bandTestDate(i), 20, bank, 2, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.Rest != 0 {
		t.Fatalf("Rest = %d, want negative raw bank values clamped to display scale before percentile", bands.Rest)
	}
}

func bandTestDate(daysAgo int) string {
	return time.Now().AddDate(0, 0, -daysAgo).Format("2006-01-02")
}

type energySnapshotSeed struct {
	date           string
	hour           int
	bank           int
	formulaVersion int
	flags          []string
	computedAt     time.Time
}

func energySnapshot(date string, hour, bank, formulaVersion int, flags []string) energySnapshotSeed {
	return energySnapshotAt(date, hour, bank, formulaVersion, flags, time.Now())
}

func energySnapshotAt(date string, hour, bank, formulaVersion int, flags []string, computedAt time.Time) energySnapshotSeed {
	return energySnapshotSeed{
		date:           date,
		hour:           hour,
		bank:           bank,
		formulaVersion: formulaVersion,
		flags:          flags,
		computedAt:     computedAt,
	}
}

func insertEnergySnapshots(t *testing.T, db *DB, rows ...energySnapshotSeed) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	values := make([]string, 0, len(rows))
	args := make([]any, 0, len(rows)*6)
	for i, row := range rows {
		if row.flags == nil {
			row.flags = []string{}
		}
		ts, err := time.ParseInLocation("2006-01-02 15", fmt.Sprintf("%s %02d", row.date, row.hour), time.UTC)
		if err != nil {
			t.Fatalf("parse test ts date=%s hour=%d: %v", row.date, row.hour, err)
		}
		base := i*6 + 1
		values = append(values, fmt.Sprintf("($%d, $%d, $%d, 0, 0, $%d, '{}'::jsonb, $%d, $%d)",
			base, base+1, base+2, base+3, base+4, base+5))
		args = append(args, ts, row.date, row.bank, row.formulaVersion, row.flags, row.computedAt)
	}
	_, err := db.pool.Exec(ctx, `
		INSERT INTO energy_snapshots
			(ts_bucket, date, bank, drain_delta, restore_delta, formula_version, components, flags, computed_at)
		VALUES `+strings.Join(values, ", "), args...)
	if err != nil {
		t.Fatalf("insert %d energy snapshots: %v", len(rows), err)
	}
}

// v4 does not change drain coefficients, so non-default energy settings keep
// v3 snapshots compatible. Only rows from before a settings change drop out.
func TestComputeUserVerdictBands_V3CompatibleWithV4UnderCustomSettings(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"energy.formula_version": "4",
		"energy.alpha_factor": "1.2", "energy.stress_drain_enabled": "true"}); err != nil {
		t.Fatal(err)
	}
	rows := make([]energySnapshotSeed, 0, 35)
	for i := 0; i < 5; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 70+i, 4, nil))
	}
	for i := 5; i < 35; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 30+i, 3, nil))
	}
	insertEnergySnapshots(t, db, rows...)

	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.CalibrationMode != "personal_mixed_formula_warmup" {
		t.Fatalf("CalibrationMode = %q, want personal_mixed_formula_warmup", bands.CalibrationMode)
	}
	if bands.LatestFormulaDays != 5 || bands.CompatibleFormulaDays != 35 {
		t.Fatalf("counts latest:%d compatible:%d, want 5/35", bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}

// A coarse night (duration_only) and a night with unrecorded awake time
// (efficiency_unknown) are real inputs: they stay in the calibration sample.
// Only a held night (missing_sleep_input) is excluded.
func TestComputeUserVerdictBands_DurationOnlyAndEfficiencyUnknownStayInTheSample(t *testing.T) {
	db, cleanup := testEnergyDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"energy.formula_version": "5"}); err != nil {
		t.Fatal(err)
	}
	rows := []energySnapshotSeed{
		energySnapshot(bandTestDate(0), 20, 70, 5, nil),
		energySnapshot(bandTestDate(1), 20, 71, 5, []string{"duration_only"}),
		energySnapshot(bandTestDate(2), 20, 72, 5, []string{"efficiency_unknown"}),
		energySnapshot(bandTestDate(3), 20, 73, 5, []string{"duration_only", "efficiency_unknown"}),
		energySnapshot(bandTestDate(4), 20, 74, 5, nil),
		energySnapshot(bandTestDate(5), 20, 90, 5, []string{"missing_sleep_input"}),
	}
	for i := 6; i < 36; i++ {
		rows = append(rows, energySnapshot(bandTestDate(i), 20, 30+i, 4, nil))
	}
	insertEnergySnapshots(t, db, rows...)
	bands, err := db.ComputeUserVerdictBands(context.Background())
	if err != nil {
		t.Fatalf("ComputeUserVerdictBands: %v", err)
	}
	if bands.UsedDays != 35 || bands.LatestFormulaDays != 5 || bands.CompatibleFormulaDays != 35 {
		t.Fatalf("counts used:%d latest:%d compatible:%d, want 35/5/35 (duration_only and efficiency_unknown days are samples)", bands.UsedDays, bands.LatestFormulaDays, bands.CompatibleFormulaDays)
	}
}
