package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// The Energy macros against results pinned from the former Go formulas
// (the EnergyBank v2 solver with DrainV2, AsymptoticCapacity and SleepQuality,
// ChooseVerdictV2, BuildVerdictReasonV2 and ApplyStressFlagVerdictOverride).
// The fixtures energy_bank_cases.json.gz and energy_verdict_cases.json.gz
// were generated once before those formulas were deleted and hold every input
// and result.

// fp returns a *float64 for compact test setup.
func fp(v float64) *float64 { return &v }

// energyIterStart is the first window index that feeds the bank iteration
// (indices below it only supply imputation lookback).
const energyIterStart = 7

// goldenNum is a float64 that survives JSON when it is NaN or infinite.
type goldenNum float64

func (n goldenNum) MarshalJSON() ([]byte, error) {
	f := float64(n)
	switch {
	case math.IsNaN(f):
		return []byte(`"NaN"`), nil
	case math.IsInf(f, 1):
		return []byte(`"+Inf"`), nil
	case math.IsInf(f, -1):
		return []byte(`"-Inf"`), nil
	}
	return []byte(strconv.FormatFloat(f, 'g', -1, 64)), nil
}

func (n *goldenNum) UnmarshalJSON(b []byte) error {
	s := string(b)
	switch s {
	case `"NaN"`:
		*n = goldenNum(math.NaN())
	case `"+Inf"`, `"Infinity"`:
		*n = goldenNum(math.Inf(1))
	case `"-Inf"`, `"-Infinity"`:
		*n = goldenNum(math.Inf(-1))
	default:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return err
		}
		*n = goldenNum(f)
	}
	return nil
}

type goldenBankCfg struct {
	Alpha, Beta, ZThreshold goldenNum
	StressDrainEnabled      bool
	AlphaFactor             goldenNum
	FormulaVersion          int
}

type energyBankGoldenDay struct {
	Total, Deep, Rem, Awake, Core, Kcal, HRLoad *goldenNum
	Flags                                       []string
}

type energyBankGoldenCase struct {
	Name string
	Cfg  goldenBankCfg
	Days []energyBankGoldenDay
	Want energyBankGoldenResult
	// MacroWant is set only where the macro deliberately differs from the
	// former Go solver; Divergence says how.
	MacroWant  *energyBankGoldenResult
	Divergence string
}

// energyBankGoldenResult is BankResult with components that may be non-finite.
type energyBankGoldenResult struct {
	Bank, Display            int
	State                    string
	Flags                    []string
	FormulaVersion           int
	AlphaUsed                goldenNum
	TodayDrain, TodayRestore int
	Components               map[string]goldenNum
}

func goldenBankResult(r BankResult) energyBankGoldenResult {
	out := energyBankGoldenResult{r.Bank, r.Display, r.State, r.Flags, r.FormulaVersion, goldenNum(r.AlphaUsed), r.TodayDrain, r.TodayRestore, nil}
	if r.Components != nil {
		out.Components = map[string]goldenNum{}
		for k, v := range r.Components {
			out.Components[k] = goldenNum(v)
		}
	}
	return out
}

func (d energyBankGoldenDay) inputs() dailyInputs {
	p := func(n *goldenNum) *float64 {
		if n == nil {
			return nil
		}
		v := float64(*n)
		return &v
	}
	return dailyInputs{SleepTotal: p(d.Total), SleepDeep: p(d.Deep), SleepRem: p(d.Rem), SleepAwake: p(d.Awake), SleepCore: p(d.Core),
		ActiveKcal: p(d.Kcal), SustainedHRLoad: p(d.HRLoad), StressFlags: d.Flags}
}

const energyGoldenDate = "2026-10-15"

func (c energyBankGoldenCase) window() map[string]dailyInputs {
	out := map[string]dailyInputs{}
	for i, d := range c.Days {
		out[subtractDays(energyGoldenDate, energyWindowDays-1-i)] = d.inputs()
	}
	return out
}

func (c energyBankGoldenCase) config() EnergyConfig {
	return EnergyConfig{Alpha: float64(c.Cfg.Alpha), Beta: float64(c.Cfg.Beta), ZThreshold: float64(c.Cfg.ZThreshold), StressDrainEnabled: c.Cfg.StressDrainEnabled,
		AlphaFactor: float64(c.Cfg.AlphaFactor), AlphaFactorSource: "default", FormulaVersion: c.Cfg.FormulaVersion}
}

func (s *DB) energyGoldenBank(t *testing.T, c energyBankGoldenCase) BankResult {
	t.Helper()
	got, _, err := s.readEnergyBankSQL(context.Background(), energyGoldenDate, c.config(), c.window())
	if err != nil {
		t.Fatalf("%s: %v", c.Name, err)
	}
	return got
}

// energyGoldenBankNonFinite runs the solver on a window with NaN or infinite
// inputs. The audit components then hold "NaN" strings that the production
// reader's float64 map cannot take, so the components are scanned as raw JSON
// here; every other column is the one the production query returns.
func (s *DB) energyGoldenBankNonFinite(t *testing.T, c energyBankGoldenCase) energyBankGoldenResult {
	t.Helper()
	cfg, selected := c.config(), c.window()
	args := []any{energyGoldenDate, cfg.FormulaVersion, cfg.Alpha, cfg.AlphaFactor, cfg.StressDrainEnabled, cfg.Beta}
	var columns [6][]*float64
	var core []*float64
	for i := 0; i < energyWindowDays; i++ {
		d := selected[subtractDays(energyGoldenDate, energyWindowDays-1-i)]
		core = append(core, d.SleepCore)
		for col, value := range [...]*float64{d.SleepTotal, d.SleepDeep, d.SleepRem, d.SleepAwake, d.ActiveKcal, d.SustainedHRLoad} {
			columns[col] = append(columns[col], value)
		}
	}
	for _, column := range columns {
		args = append(args, column)
	}
	args = append(args, selected[energyGoldenDate].StressFlags, core, make([]*float64, energyWindowDays))
	var r BankResult
	var components []byte
	var trace energyTrace
	err := s.pool.QueryRow(context.Background(), energyRunSQL+energySelectedDaysSQL+energySolverCTE+energyResultSQL+" from energy_result", args...).Scan(
		&r.Bank, &r.Display, &r.State, &r.Flags, &r.FormulaVersion, &r.AlphaUsed, &r.TodayDrain, &r.TodayRestore, &components,
		&trace.bank, &trace.quality, &trace.restore, &trace.incoming, &trace.beforeClamp)
	if err != nil {
		t.Fatalf("%s: %v", c.Name, err)
	}
	if len(r.Flags) == 0 {
		r.Flags = nil
	}
	out := goldenBankResult(r)
	if components != nil && string(components) != "null" {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(components, &raw); err != nil {
			t.Fatalf("%s: components %s: %v", c.Name, components, err)
		}
		out.Components = map[string]goldenNum{}
		for k, v := range raw {
			// Boolean parts (efficiency_used) read as 1 / 0, like EnergyComponents.
			switch string(v) {
			case "true":
				v = json.RawMessage("1")
			case "false":
				v = json.RawMessage("0")
			}
			var n goldenNum
			if err := json.Unmarshal(v, &n); err != nil {
				t.Fatalf("%s: component %s=%s: %v", c.Name, k, v, err)
			}
			out.Components[k] = n
		}
	}
	return out
}

func TestEnergyBankMacroMatchesGolden(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var golden struct{ Cases []energyBankGoldenCase }
	goldenfix.Read(t, "energy_bank_cases.json.gz", &golden)
	if len(golden.Cases) < 500 {
		t.Fatalf("fixture holds %d cases", len(golden.Cases))
	}
	byName := map[string]BankResult{}
	update := os.Getenv("UPDATE_ENERGY_GOLDEN") == "1"
	var changed []string
	for ci, c := range golden.Cases {
		var got BankResult
		var gotGolden energyBankGoldenResult
		if strings.HasPrefix(c.Name, "drain nan_") || strings.HasPrefix(c.Name, "drain inf_") {
			gotGolden = db.energyGoldenBankNonFinite(t, c)
		} else {
			got = db.energyGoldenBank(t, c)
			gotGolden = goldenBankResult(got)
		}
		if update {
			// Regenerate: the macro is the only formula source. Record what moved.
			if d := goldenfix.Diff(gotGolden, c.Want); d != "" {
				changed = append(changed, fmt.Sprintf("%s: %s | bank %d -> %d flags %v -> %v", c.Name, d, c.Want.Bank, gotGolden.Bank, c.Want.Flags, gotGolden.Flags))
			}
			golden.Cases[ci].Want = gotGolden
			golden.Cases[ci].Cfg.FormulaVersion = energyFormulaVersionForGolden
			golden.Cases[ci].MacroWant, golden.Cases[ci].Divergence = nil, ""
			byName[c.Name] = got
			continue
		}
		want := c.Want
		if c.MacroWant != nil {
			if c.Divergence == "" {
				t.Fatalf("%s: MacroWant without a Divergence note", c.Name)
			}
			want = *c.MacroWant
		}
		if d := goldenfix.Diff(gotGolden, want); d != "" {
			t.Fatalf("%s: macro differs from golden: %s\n got  %+v\n want %+v", c.Name, d, gotGolden, want)
		}
		byName[c.Name] = got
		// Sleep quality stays in [0, 1] for every plausible night.
		if strings.HasPrefix(c.Name, "sleep quality") {
			if sq, ok := got.Components["sleep_quality"]; ok && (sq < 0 || sq > 1) {
				t.Fatalf("%s: sleep quality %v outside [0,1]", c.Name, sq)
			}
		}
	}

	if update {
		if err := goldenfix.Write("energy_bank_cases.json.gz", golden); err != nil {
			t.Fatal(err)
		}
		t.Logf("energy_bank_cases regenerated: %d of %d cases changed\n%s", len(changed), len(golden.Cases), strings.Join(changed, "\n"))
		return
	}

	// Product rules that the pinned numbers must keep expressing.
	r := byName["all clean is fresh"]
	if r.State != "fresh" || r.Bank < 50 || r.Bank > 60 || r.Display != r.Bank || r.AlphaUsed == 0 || r.Components == nil {
		t.Errorf("clean window: %+v", r)
	}
	if r := byName["one missing day stays fresh"]; r.State != "fresh" {
		t.Errorf("one missing day: state %q", r.State)
	}
	if r := byName["two missing days is estimated"]; r.State != "estimated" {
		t.Errorf("two missing days: state %q", r.State)
	}
	if r := byName["five consecutive missing is stale"]; r.State != "stale" || r.Components != nil {
		t.Errorf("five consecutive missing: %+v", r)
	}
	if r := byName["scattered many missing is stale"]; r.State != "stale" {
		t.Errorf("scattered missing: state %q", r.State)
	}
	if r := byName["high drain pushes negative"]; r.Bank > -40 || r.Display != 0 {
		t.Errorf("high drain: bank %d display %d", r.Bank, r.Display)
	}
	if r := byName["perfect sleep pins high"]; r.Bank != 100 || r.Display != 100 {
		t.Errorf("perfect sleep: bank %d display %d", r.Bank, r.Display)
	}
	if r := byName["all missing is stale"]; r.State != "stale" || r.TodayDrain != 0 || r.TodayRestore != 0 {
		t.Errorf("all missing: %+v", r)
	}
	if r := byName["all clean is fresh"]; r.TodayDrain != 40 || r.TodayRestore < 35 || r.TodayRestore > 50 {
		t.Errorf("deltas: drain %d restore %d", r.TodayDrain, r.TodayRestore)
	}
	// Formula 5: a night without usable sleep input is never imputed; the bank
	// holds (no restore) and the day carries missing_sleep_input.
	// An earlier partial row holds its own step only; the converged bank is the clean one.
	if r := byName["partial sleep row imputed"]; r.State != "fresh" || r.Bank != byName["all clean is fresh"].Bank {
		t.Errorf("partial sleep row must not move the converged bank: %+v", r)
	}
	if r := byName["today missing flagged not state"]; r.State != "fresh" || len(r.Flags) != 1 || r.Flags[0] != "missing_sleep_input" || r.TodayRestore != 0 {
		t.Errorf("today missing: %+v", r)
	}
	if byName["multi night perfect sleep"].Bank <= byName["multi night poor sleep 0.5"].Bank {
		t.Errorf("perfect nights must beat poor nights: %d vs %d", byName["multi night perfect sleep"].Bank, byName["multi night poor sleep 0.5"].Bank)
	}
	// One day from the documented walk: 7 h of sleep against the 7 h default need
	// (rev. 5; it was 0.875 against 8 h), 700 kcal at 0.08 = 56 drain.
	if sq := byName["end to end one day night"].Components["sleep_quality"]; math.Abs(sq-1) > 1e-9 {
		t.Errorf("end to end sleep quality %v, want 1", sq)
	}
	for _, name := range []string{"drain v2_default_alpha_typical_day", "drain stress_enabled_anxious_day"} {
		if _, ok := byName[name]; !ok {
			t.Errorf("missing drain case %q", name)
		}
	}
	if r := byName["drain stress_enabled_anxious_day"]; r.TodayDrain != 46 {
		t.Errorf("anxious day drain %d, want 46", r.TodayDrain)
	}
}

// energyFormulaVersionForGolden is the formula revision the pinned cases run under.
const energyFormulaVersionForGolden = 5

// The iteration starts from a fixed seed; any other seed must reach the same
// bank within a point (the property that lets the seed stay unpersisted).
func TestEnergyBankMacroSeedConvergence(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var golden struct{ Cases []energyBankGoldenCase }
	goldenfix.Read(t, "energy_bank_cases.json.gz", &golden)
	var clean energyBankGoldenCase
	for _, c := range golden.Cases {
		if c.Name == "all clean is fresh" {
			clean = c
		}
	}
	want := db.energyGoldenBank(t, clean).Bank
	cfg := clean.config()
	days := clean.Days
	for _, seed := range []float64{0, 25, 75, 100} {
		bank := seed
		for i := energyIterStart; i < energyWindowDays; i++ {
			d := days[i].inputs()
			sq := 0.0
			if d.SleepTotal != nil {
				sq = sleepQualityForTest(*d.SleepTotal, zeroIfNil(d.SleepDeep), zeroIfNil(d.SleepRem), zeroIfNil(d.SleepAwake))
			}
			drain := 0.0
			if d.ActiveKcal != nil {
				drain = cfg.EffectiveAlpha() * *d.ActiveKcal
			}
			bank = math.Max(-50, math.Min(100, bank+(100-bank)*sq-drain))
		}
		if got := int(bank + 0.5); got-want > 1 || want-got > 1 {
			t.Fatalf("seed %v should converge to %d, got %d", seed, want, got)
		}
	}
}

// sleepQualityForTest restates the sleep quality definition so the seed
// walk above stays independent of the macro it checks.
func sleepQualityForTest(total, deep, rem, awake float64) float64 {
	if total <= 0 {
		return 0
	}
	duration := math.Max(0, math.Min(1, total/7))
	efficiency := total / (total + awake)
	structure := math.Max(0.5, 1-math.Max(0, 0.15-deep/total)-math.Max(0, 0.20-rem/total))
	return duration * efficiency * structure
}

type energyVerdictGoldenCase struct {
	Name       string
	HRVZ       float64
	Bank       int
	Bands      [3]int
	Flags      []string
	Confidence string
	Pattern    string
	Verdict    string
	// ReasonKey is the energy_reason_* key (without the prefix) the former Go
	// code chose; the text is rendered from the current copy so that copy
	// edits do not touch the fixture. Rebound appends the rebound addon.
	ReasonKey string
	Rebound   bool
}

func (c energyVerdictGoldenCase) wantReason(lang string) string {
	ls := health.GetStrings(lang)
	text := ls["energy_reason_"+c.ReasonKey]
	if c.Rebound {
		text += " " + ls["energy_reason_rebound_addon"]
	}
	return text
}

func (c energyVerdictGoldenCase) apply(t *testing.T, db *DB, lang string) *health.EnergyBank {
	t.Helper()
	resp := &health.BriefingResponse{
		EnergyBank:       &health.EnergyBank{Current: c.Bank, HRVZRaw: c.HRVZ, Flags: c.Flags},
		IllnessSuspicion: &health.IllnessSuspicion{Confidence: c.Confidence, Pattern: c.Pattern},
	}
	bands := health.VerdictBands{Rest: c.Bands[0], Recovery: c.Bands[1], PushHard: c.Bands[2]}
	if err := db.applySnapshotGuidanceSQL(context.Background(), resp, bands, health.GetStrings(lang)); err != nil {
		t.Fatalf("%s: %v", c.Name, err)
	}
	return resp.EnergyBank
}

func TestEnergyGuidanceMacroMatchesGolden(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var golden struct{ Cases []energyVerdictGoldenCase }
	goldenfix.Read(t, "energy_verdict_cases.json.gz", &golden)
	if len(golden.Cases) < 2000 {
		t.Fatalf("fixture holds %d cases", len(golden.Cases))
	}
	verdicts := map[string]int{}
	for _, c := range golden.Cases {
		for _, lang := range []string{"en", "ru", "sr"} {
			got := c.apply(t, db, lang)
			if got.ActionVerdict != c.Verdict || got.VerdictReason != c.wantReason(lang) {
				t.Fatalf("%s/%s: macro %s %q, golden %s %q", c.Name, lang, got.ActionVerdict, got.VerdictReason, c.Verdict, c.wantReason(lang))
			}
		}
		verdicts[c.Verdict]++
	}
	for _, v := range []string{"rest", "active_recovery", "moderate", "push_hard"} {
		if verdicts[v] == 0 {
			t.Errorf("no case ends in %s: %v", v, verdicts)
		}
	}
}

// The verdict reason must not name a cause that did not fire. These checks
// cover the two paths where one reason key serves several triggers.
func assertReasonAvoids(t *testing.T, lang, reason string, causes []string) {
	t.Helper()
	if strings.TrimSpace(reason) == "" {
		t.Fatalf("%s reason is empty", lang)
	}
	lower := strings.ToLower(reason)
	for _, cause := range causes {
		if strings.Contains(lower, cause) {
			t.Errorf("%s reason names %q although it did not fire: %q", lang, cause, reason)
		}
	}
}

// active_recovery chosen by HRV alone, with a high bank and no activity: the
// reason must not blame today's activity or a low reserve.
func TestEnergyGuidanceHRVOnlyActiveRecoveryDoesNotBlameActivity(t *testing.T) {
	db, done := testDB(t)
	defer done()
	c := energyVerdictGoldenCase{Name: "hrv only", HRVZ: -0.6, Bank: 80, Bands: [3]int{15, 41, 55}}
	for _, lang := range []string{"en", "ru", "sr"} {
		got := c.apply(t, db, lang)
		if got.ActionVerdict != "active_recovery" {
			t.Fatalf("%s verdict = %q, want active_recovery from HRV alone", lang, got.ActionVerdict)
		}
		assertReasonAvoids(t, lang, got.VerdictReason, []string{
			"activit", "активност", "aktivnost", "reserve", "запас", "rezerv", "energy is low",
		})
	}
}

// The reason of a qualitative template carries no number (the bar shows it).
func TestEnergyGuidanceReasonIsQualitative(t *testing.T) {
	db, done := testDB(t)
	defer done()
	c := energyVerdictGoldenCase{Name: "qualitative", HRVZ: 0, Bank: 47, Bands: [3]int{15, 41, 55}}
	got := c.apply(t, db, "en")
	if got.ActionVerdict != "active_recovery" && got.ActionVerdict != "moderate" {
		t.Fatalf("verdict %q", got.ActionVerdict)
	}
	if strings.Contains(got.VerdictReason, "%!") || strings.Contains(got.VerdictReason, "47") || got.VerdictReason == "" {
		t.Fatalf("reason %q must be non-empty, qualitative and free of format leftovers", got.VerdictReason)
	}
}
