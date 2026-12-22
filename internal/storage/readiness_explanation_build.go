package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// readinessExplanationSetting is the per-tenant switch (settings table, default
// off) that lets the morning briefing carry ReadinessExplanation.
const readinessExplanationSetting = "readiness_explanation_enabled"

// readinessExplainResultSQL reads every macro output the explanation needs. It
// follows readinessScoresSQL (the Go evaluator of readiness_score_v1) and does
// not touch the decision journal. $3 is ScoreVersion, used only for the
// input_hash that matches the decision receipts.
const readinessExplainResultSQL = ` select target_date,status,raw_score,display_score,band,
	coalesce(confidence,''),coalesce(cap_reason,''),
	hrv_contribution,rhr_contribution,sleep_contribution,
	hrv_skip_reason,rhr_skip_reason,sleep_skip_reason,
	numerator,denominator,evidence_reason,after_evidence,after_quality,low_sleep_quality,
	rhr_z,sleep_z,
	coalesce(rhr_n,0),rhr_today,rhr_recent,rhr_base,rhr_sd,
	coalesce(sleep_n,0),sleep_today,sleep_recent,sleep_base,sleep_sd,sleep_recent_sd,
	sleep_duration_penalty::float8,sleep_variability_penalty::float8,
	hrv_current_ms,hrv_recent7_mean_ms,hrv_baseline_mean_ms,hrv_baseline_sd_ms,hrv_z_today,hrv_z_trend,
	sleep_z_raw,sleep_z_clipped,present_weight,coalesce(components_present,'{}'),
	(select encode(sha256(convert_to(jsonb_build_array($3::integer,
		jsonb_build_object('reader',$2::text,'effective',e.input))::text,'UTF8')),'hex')
	 from jsonb_array_elements($1::jsonb) e(input) where e.input->>'Date'=scores.target_date)
	from scores order by target_date`

// readinessExplainScoresSQL is readinessScoresSQL with the final briefing
// illness: $4 is the final illness confidence, merged with the evidence illness
// exactly as the decision replay does (high over moderate over the evidence
// value). The headline is not an argument: formula 4 derives it from the
// headline inputs of the receipt, as the briefing's headline_v1 does (formula 5: headline_v2 over the
// night series and the sleep inputs of the receipt).
func explainWithFinalIllness(scoresSQL string) string {
	const from = `"Illness" as illness,`
	const to = `case when 'high' in ("Illness",$4::text) then 'high' when 'moderate' in ("Illness",$4::text) then 'moderate'
		else "Illness" end as illness,`
	if strings.Count(scoresSQL, from) != 1 {
		panic("the readiness evaluator no longer has the illness projection the explanation builder rewrites")
	}
	return strings.Replace(scoresSQL, from, to, 1)
}

var readinessExplainScoresSQL = explainWithFinalIllness(readinessScoresSQL)
var readinessExplainScoresV8SQL = explainWithFinalIllness(readinessScoresV8SQL)

// The extra columns of readiness_score_v5 the explanation of formula 5 reads: calendar baseline and recent
// counts and the night facts. They follow the shared columns of readinessExplainResultSQL.
const readinessExplainTail = "\n\tfrom scores order by target_date"
const readinessExplainResultV5Extra = ",\n\tcoalesce(rhr_baseline_n,0),coalesce(hrv_baseline_n,0),coalesce(sleep_baseline_n,0)," +
	"coalesce(rhr_recent_n,0),coalesce(hrv_recent_n,0),coalesce(hrv_n,0),coalesce(rhr_night_n,0),coalesce(hrv_night_n,0),hrv_quality,rhr_z_today,rhr_z_trend,sleep_z_today,sleep_z_trend" + readinessExplainTail

func readinessExplainQuerySQL(inputs []readinessScoreInput) string {
	if readinessFormula(inputs) == legacyReadinessFormula {
		return readinessExplainScoresSQL + readinessExplainResultSQL
	}
	if !strings.HasSuffix(readinessExplainResultSQL, readinessExplainTail) {
		panic("readinessExplainResultSQL tail changed")
	}
	return readinessExplainScoresV8SQL + strings.TrimSuffix(readinessExplainResultSQL, readinessExplainTail) + readinessExplainResultV5Extra
}

// readinessMacroRow is one readiness_score_v1 output row with the additive
// explanation columns. Nullable columns are pointers.
type readinessMacroRow struct {
	Date                    string   `json:"target_date"`
	Status                  string   `json:"status"`
	Raw                     *int     `json:"raw_score"`
	Display                 *int     `json:"display_score"`
	Band                    *string  `json:"band"`
	Confidence              string   `json:"confidence"`
	CapReason               string   `json:"cap_reason"`
	HRVContribution         *float64 `json:"hrv_contribution"`
	RHRContribution         *float64 `json:"rhr_contribution"`
	SleepContribution       *float64 `json:"sleep_contribution"`
	HRVSkip                 *string  `json:"hrv_skip_reason"`
	RHRSkip                 *string  `json:"rhr_skip_reason"`
	SleepSkip               *string  `json:"sleep_skip_reason"`
	Numerator               *float64 `json:"numerator"`
	Denominator             *float64 `json:"denominator"`
	EvidenceReason          *string  `json:"evidence_reason"`
	AfterEvidence           *int     `json:"after_evidence"`
	AfterQuality            *int     `json:"after_quality"`
	LowSleepQuality         *bool    `json:"low_sleep_quality"`
	RHRZ                    *float64 `json:"rhr_z"`
	SleepZ                  *float64 `json:"sleep_z"`
	RHRN                    int64    `json:"rhr_n"`
	RHRToday                *float64 `json:"rhr_today"`
	RHRRecent               *float64 `json:"rhr_recent"`
	RHRBase                 *float64 `json:"rhr_base"`
	RHRSD                   *float64 `json:"rhr_sd"`
	SleepN                  int64    `json:"sleep_n"`
	SleepToday              *float64 `json:"sleep_today"`
	SleepRecent             *float64 `json:"sleep_recent"`
	SleepBase               *float64 `json:"sleep_base"`
	SleepSD                 *float64 `json:"sleep_sd"`
	SleepRecentSD           *float64 `json:"sleep_recent_sd"`
	SleepDurationPenalty    *float64 `json:"sleep_duration_penalty"`
	SleepVariabilityPenalty *float64 `json:"sleep_variability_penalty"`
	HRVCurrent              *float64 `json:"hrv_current_ms"`
	HRVRecent7              *float64 `json:"hrv_recent7_mean_ms"`
	HRVBaseMean             *float64 `json:"hrv_baseline_mean_ms"`
	HRVBaseSD               *float64 `json:"hrv_baseline_sd_ms"`
	HRVZToday               *float64 `json:"hrv_z_today"`
	HRVZTrend               *float64 `json:"hrv_z_trend"`
	SleepZRaw               *float64 `json:"sleep_z_raw"`
	SleepZClipped           *float64 `json:"sleep_z_clipped"`
	PresentWeight           *float64 `json:"present_weight"`
	ComponentsPresent       []string `json:"components_present"`
	InputHash               *string  `json:"input_hash"`

	// Formula 5 only: calendar window counts and night facts (zero otherwise).
	RHRBaselineN, HRVBaselineN, SleepBaselineN int64   `json:"-"`
	RHRRecentN, HRVRecentN, HRVN               int64   `json:"-"`
	RHRNightN, HRVNightN                       int64   `json:"-"`
	HRVQuality                                 *string `json:"-"`
	// Formula 7: the heart-rate z terms the score used (spread floored at 1 bpm). The explanation macro takes
	// them instead of recomputing (today - base) / sd, so its terms add up to rhr_z (nil for older formulas).
	RHRZToday *float64 `json:"rhr_z_today"`
	RHRZTrend *float64 `json:"rhr_z_trend"`
	// Formula 8: the sleep z terms the score used (the trend term is the six previous nights, so today's night
	// counts once). The explanation macro takes them instead of recomputing (nil for older formulas).
	SleepZToday *float64 `json:"sleep_z_today"`
	SleepZTrend *float64 `json:"sleep_z_trend"`
}

// readinessExplanationCalc is the output of readiness_explanation_v1: every
// number of the explanation. Go only copies it into the response.
type readinessExplanationCalc struct {
	Intercept           float64                       `json:"intercept"`
	Scale               float64                       `json:"scale"`
	Clip                [2]float64                    `json:"clip"`
	PreClip             float64                       `json:"pre_clip"`
	Clipped             float64                       `json:"clipped"`
	Rounded             int                           `json:"rounded"`
	Components          []health.ExplanationComponent `json:"components"`
	Caps                []health.ExplanationCap       `json:"caps"`
	PreviousDay         *health.ExplanationComparison `json:"previous_day"`
	Baseline            *health.ExplanationComparison `json:"baseline"`
	MoversVsPreviousDay []health.ExplanationMover     `json:"movers_vs_previous_day"`
	MoversVsBaseline    []health.ExplanationMover     `json:"movers_vs_baseline"`

	// Decisions of the sibling macros (readiness_top_movers_v1,
	// readiness_baseline_state_v1), filled by readReadinessExplanationDecisions.
	TopMoversVsPreviousDay []health.ExplanationMover `json:"-"`
	TopMoversVsBaseline    []health.ExplanationMover `json:"-"`
	BaselineStates         []readinessBaselineState  `json:"-"`
}

// readReadinessExplanationCalc evaluates readiness_explanation_v1 on the
// morning macro row and the history-reader rows of the previous 30 dates.
func (s *DB) readReadinessExplanationCalc(ctx context.Context, today readinessMacroRow, history []readinessMacroRow) (*readinessExplanationCalc, error) {
	type srcRow struct {
		Src string `json:"src"`
		readinessMacroRow
	}
	rows := make([]srcRow, 0, len(history)+1)
	rows = append(rows, srcRow{"today", today})
	for _, h := range history {
		rows = append(rows, srcRow{"history", h})
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	var out string
	if err := s.pool.QueryRow(ctx, dbtmetrics.ReadinessExplanationSQL(readinessExplanationRowsFrom), json.RawMessage(payload)).Scan(&out); err != nil {
		return nil, err
	}
	var calc readinessExplanationCalc
	if err := json.Unmarshal([]byte(out), &calc); err != nil {
		return nil, err
	}
	return &calc, nil
}

const readinessExplanationRowsFrom = `jsonb_to_recordset($1::jsonb) as x(
	src text, target_date text, raw_score int, display_score int, cap_reason text, evidence_reason text,
	after_evidence int, after_quality int, low_sleep_quality bool, numerator float8, denominator float8,
	hrv_contribution float8, rhr_contribution float8, sleep_contribution float8,
	hrv_z_today float8, hrv_z_trend float8, rhr_z float8, rhr_z_today float8, rhr_z_trend float8, rhr_today float8, rhr_recent float8, rhr_base float8, rhr_sd float8,
	sleep_z float8, sleep_today float8, sleep_recent float8, sleep_base float8, sleep_sd float8,
	sleep_duration_penalty float8, sleep_variability_penalty float8, sleep_z_raw float8, sleep_z_clipped float8,
	sleep_z_today float8, sleep_z_trend float8)`

// readReadinessMacroRows evaluates the macro in Go for the inputs, in input
// order, without publications and without journaling.
func (s *DB) readReadinessMacroRows(ctx context.Context, reader string, inputs []readinessScoreInput, headline, finalIllness string) ([]readinessMacroRow, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(inputs)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, readinessExplainQuerySQL(inputs), json.RawMessage(payload), reader, readinessFormula(inputs), finalIllness)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]readinessMacroRow, 0, len(inputs))
	for rows.Next() {
		var r readinessMacroRow
		dest := []any{&r.Date, &r.Status, &r.Raw, &r.Display, &r.Band, &r.Confidence, &r.CapReason,
			&r.HRVContribution, &r.RHRContribution, &r.SleepContribution,
			&r.HRVSkip, &r.RHRSkip, &r.SleepSkip,
			&r.Numerator, &r.Denominator, &r.EvidenceReason, &r.AfterEvidence, &r.AfterQuality, &r.LowSleepQuality,
			&r.RHRZ, &r.SleepZ,
			&r.RHRN, &r.RHRToday, &r.RHRRecent, &r.RHRBase, &r.RHRSD,
			&r.SleepN, &r.SleepToday, &r.SleepRecent, &r.SleepBase, &r.SleepSD, &r.SleepRecentSD,
			&r.SleepDurationPenalty, &r.SleepVariabilityPenalty,
			&r.HRVCurrent, &r.HRVRecent7, &r.HRVBaseMean, &r.HRVBaseSD, &r.HRVZToday, &r.HRVZTrend,
			&r.SleepZRaw, &r.SleepZClipped, &r.PresentWeight, &r.ComponentsPresent,
			&r.InputHash}
		if readinessFormula(inputs) != legacyReadinessFormula {
			dest = append(dest, &r.RHRBaselineN, &r.HRVBaselineN, &r.SleepBaselineN, &r.RHRRecentN, &r.HRVRecentN,
				&r.HRVN, &r.RHRNightN, &r.HRVNightN, &r.HRVQuality, &r.RHRZToday, &r.RHRZTrend, &r.SleepZToday, &r.SleepZTrend)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		if len(out) >= len(inputs) || r.Date != inputs[len(out)].Date {
			return nil, fmt.Errorf("unexpected readiness date %q", r.Date)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(inputs) {
		return nil, fmt.Errorf("readiness returned %d of %d dates", len(out), len(inputs))
	}
	return out, nil
}

// explanationBaselines copies the baseline center and spread; the state and
// the observation count come from readiness_baseline_state_v1 (calc).
func explanationBaselines(r readinessMacroRow, states []readinessBaselineState, nightMode bool) []health.ExplanationBaseline {
	centers := map[string][2]*float64{"hrv": {r.HRVBaseMean, r.HRVBaseSD}, "rhr": {r.RHRBase, r.RHRSD}, "sleep": {r.SleepBase, r.SleepSD}}
	if nightMode { // formula 7: the floored spread the score judged with (nightRHRSpread, nightHRVSpread)
		centers["hrv"] = [2]*float64{r.HRVBaseMean, nightHRVSpread(r)}
		centers["rhr"] = [2]*float64{r.RHRBase, nightRHRSpread(r)}
	}
	skips := map[string]*string{"hrv": r.HRVSkip, "rhr": r.RHRSkip, "sleep": r.SleepSkip}
	out := make([]health.ExplanationBaseline, 0, len(states))
	for _, st := range states {
		window := "days_8_30"
		if nightMode && st.Key != "sleep" {
			window = "nights_8_30" // calendar window D-29..D-7 of the nights of one cohort
		}
		b := health.ExplanationBaseline{Key: st.Key, Window: window, State: st.State, N: st.N}
		// Formula 7: a baseline without 3 fresh nights is not usable (skip reason stale_baseline, the monitor's
		// reason stale). It is shown as not enough observations, without a center, as the monitor shows it.
		if skip := skips[st.Key]; skip != nil && *skip == "stale_baseline" {
			b.State = "insufficient_observations"
		}
		if b.State != "insufficient_observations" {
			b.Center, b.Spread = centers[st.Key][0], centers[st.Key][1]
		}
		out = append(out, b)
	}
	return out
}

func explanationInputs(in readinessScoreInput, r readinessMacroRow) []health.ExplanationInput {
	if in.NightMode {
		return nightExplanationInputs(in, r)
	}
	inputs := []health.ExplanationInput{}
	value := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		c := *v
		return &c
	}
	recentN := func(total int) int { return min(total, 7) }
	if r.HRVContribution != nil {
		samples := in.Samples
		if samples <= 0 {
			samples = 1
		}
		quality := "ok"
		if in.Provisional {
			quality = "provisional"
		}
		inputs = append(inputs,
			health.ExplanationInput{Key: "hrv_current_ms", Value: value(r.HRVCurrent), Unit: "ms", Window: "same_day", Quality: quality, N: samples},
			health.ExplanationInput{Key: "hrv_recent7_mean_ms", Value: value(r.HRVRecent7), Unit: "ms", Window: "7d", N: recentN(len(in.HRV))})
	}
	if r.RHRContribution != nil {
		inputs = append(inputs,
			health.ExplanationInput{Key: "rhr_today", Value: value(r.RHRToday), Unit: "bpm", Window: "same_day", N: 1},
			health.ExplanationInput{Key: "rhr_recent7_mean", Value: value(r.RHRRecent), Unit: "bpm", Window: "7d", N: recentN(int(r.RHRN))})
	}
	if r.SleepContribution != nil {
		inputs = append(inputs,
			health.ExplanationInput{Key: "sleep_today_h", Value: value(r.SleepToday), Unit: "h", Window: "same_day", N: 1, Source: in.SleepSource},
			health.ExplanationInput{Key: "sleep_recent7_mean_h", Value: value(r.SleepRecent), Unit: "h", Window: "7d", N: recentN(int(r.SleepN))},
			health.ExplanationInput{Key: "sleep_recent7_sd_h", Value: value(r.SleepRecentSD), Unit: "h", Window: "7d", N: recentN(int(r.SleepN))})
	}
	if r.LowSleepQuality != nil && *r.LowSleepQuality {
		one := 1.0
		inputs = append(inputs, health.ExplanationInput{Key: "sleep_quality_low", Value: &one, Unit: "bool", Window: "same_day", N: 1})
	}
	return inputs
}

// nightExplanationInputs are the inputs of formula 5: the night values with their window ("night" is the
// night of the date, "7n" the nights D-6..D), the night count n and the device; the counts are the real
// calendar counts, never a total minus 7.
func nightExplanationInputs(in readinessScoreInput, r readinessMacroRow) []health.ExplanationInput {
	inputs := []health.ExplanationInput{}
	value := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		c := *v
		return &c
	}
	today := func(series []health.NightValue) health.NightValue {
		if len(series) > 0 && series[0].Date == in.Date {
			return series[0]
		}
		return health.NightValue{}
	}
	// night fills the night facts of an input of the night of the date; a recent-nights input has none.
	night := func(in health.ExplanationInput, n health.NightValue) health.ExplanationInput {
		if n.Date == "" {
			return in
		}
		cov := n.CoverageH
		in.Source, in.NightDate, in.CoverageH = n.Device, n.Date, &cov
		return in
	}
	if r.HRVContribution != nil {
		quality := "ok"
		if in.NightHRVQuality == "limited" {
			quality = "limited"
		}
		inputs = append(inputs,
			night(health.ExplanationInput{Key: "hrv_current_ms", Value: value(r.HRVCurrent), Unit: "ms", Window: "night", Quality: quality, N: int(r.HRVNightN)}, today(in.NightHRV)),
			health.ExplanationInput{Key: "hrv_recent7_mean_ms", Value: value(r.HRVRecent7), Unit: "ms", Window: "7n", N: int(r.HRVRecentN)})
	}
	if r.RHRContribution != nil {
		inputs = append(inputs,
			night(health.ExplanationInput{Key: "rhr_today", Value: value(r.RHRToday), Unit: "bpm", Window: "night", N: int(r.RHRNightN)}, today(in.NightHR)),
			health.ExplanationInput{Key: "rhr_recent7_mean", Value: value(r.RHRRecent), Unit: "bpm", Window: "7n", N: int(r.RHRRecentN)})
	}
	if r.SleepContribution != nil {
		recentN := min(int(r.SleepN), 7)
		inputs = append(inputs,
			health.ExplanationInput{Key: "sleep_today_h", Value: value(r.SleepToday), Unit: "h", Window: "same_day", N: 1, Source: in.SleepSource},
			health.ExplanationInput{Key: "sleep_recent7_mean_h", Value: value(r.SleepRecent), Unit: "h", Window: "7d", N: recentN},
			health.ExplanationInput{Key: "sleep_recent7_sd_h", Value: value(r.SleepRecentSD), Unit: "h", Window: "7d", N: recentN})
	}
	if r.LowSleepQuality != nil && *r.LowSleepQuality {
		one := 1.0
		inputs = append(inputs, health.ExplanationInput{Key: "sleep_quality_low", Value: &one, Unit: "bool", Window: "same_day", N: 1})
	}
	return inputs
}

func explanationLimitations(r readinessMacroRow) []health.ExplanationLimitation {
	var out []health.ExplanationLimitation
	for _, c := range []struct {
		key     string
		present bool
		reason  *string
	}{
		{"hrv", r.HRVContribution != nil, r.HRVSkip},
		{"rhr", r.RHRContribution != nil, r.RHRSkip},
		{"sleep", r.SleepContribution != nil, r.SleepSkip},
	} {
		if c.present {
			continue
		}
		l := health.ExplanationLimitation{Code: "component_unavailable", Component: c.key}
		if c.reason != nil {
			l.Reason = *c.reason
		}
		out = append(out, l)
	}
	return out
}

// buildReadinessExplanation assembles the explanation of one morning macro row.
// All arithmetic comes from readiness_explanation_v1 (calc); Go copies the
// numbers and orders the blocks. The result is verified with
// health.VerifyReadinessExplanation; an error means the macro row does not
// reproduce a displayable explanation and none must be shown.
func buildReadinessExplanation(in readinessScoreInput, r readinessMacroRow, asOf string, calc *readinessExplanationCalc) (*health.ReadinessExplanation, error) {
	if r.Numerator == nil || r.Denominator == nil || r.InputHash == nil || calc == nil {
		return nil, fmt.Errorf("readiness macro row is not captured")
	}
	noScore := r.Raw == nil
	deref := func(v *int) int {
		if v == nil {
			return 0
		}
		return *v
	}
	band := ""
	if r.Band != nil {
		band = *r.Band
	}
	e := &health.ReadinessExplanation{
		Status: r.Status, Date: r.Date, Reader: "morning", AsOf: asOf, FormulaVersion: readinessFormula([]readinessScoreInput{in}),
		InputHash:  *r.InputHash,
		Inputs:     explanationInputs(in, r),
		Baselines:  explanationBaselines(r, calc.BaselineStates, in.NightMode),
		Components: calc.Components,
		RawScore:   deref(r.Raw), Displayed: deref(r.Display), Band: band, Confidence: r.Confidence, CapReason: r.CapReason,
		Limitations:       []health.ExplanationLimitation{},
		ComponentsPresent: r.ComponentsPresent, PresentWeight: r.PresentWeight,
	}
	e.Steps = health.ExplanationSteps{Intercept: calc.Intercept, Scale: calc.Scale, Numerator: *r.Numerator, Denominator: *r.Denominator,
		PreClip: calc.PreClip, Clip: calc.Clip, Clipped: calc.Clipped, Rounded: calc.Rounded, Caps: calc.Caps}
	e.PreviousDay, e.Baseline = calc.PreviousDay, calc.Baseline
	if in.NightMode {
		// Formula 5 optional fields: the basis of the score, the channels still gathering baseline
		// nights, and the newest eligible nights (display only, as of the date).
		e.ComponentsUsed, e.ComponentsTotal, e.ComponentsBasis = health.NightBasis(len(r.ComponentsPresent), 3, !noScore)
		for _, c := range []struct {
			key  string
			skip *string
		}{{"hrv", r.HRVSkip}, {"rhr", r.RHRSkip}} {
			if c.skip != nil && *c.skip == "insufficient_observations" {
				e.BaselineWarming = append(e.BaselineWarming, c.key)
			}
		}
		e.LatestNightHR, e.LatestNightHRV = in.LatestNightHR.Transport(), in.LatestNightHRV.Transport()
	}
	if noScore {
		// Nothing to compare: there is no score today, so no comparison and no movers.
		e.PreviousDay, e.Baseline, e.Steps.Caps = nil, nil, nil
		e.Steps.PreClip, e.Steps.Clipped, e.Steps.Rounded = 0, 0, 0
		calc.MoversVsPreviousDay, calc.MoversVsBaseline = nil, nil
		calc.TopMoversVsPreviousDay, calc.TopMoversVsBaseline = nil, nil
	}
	if e.PreviousDay == nil && !noScore {
		e.Limitations = append(e.Limitations, health.ExplanationLimitation{Code: "previous_day_unavailable"})
	}
	if e.Baseline == nil && !noScore {
		e.Limitations = append(e.Limitations, health.ExplanationLimitation{Code: "baseline_unavailable"})
	}
	e.Limitations = append(e.Limitations, explanationLimitations(r)...)
	e.MoversVsPreviousDay, e.MoversVsBaseline = calc.MoversVsPreviousDay, calc.MoversVsBaseline
	e.TopMoversVsPreviousDay, e.TopMoversVsBaseline = calc.TopMoversVsPreviousDay, calc.TopMoversVsBaseline
	if e.MoversVsPreviousDay == nil {
		e.MoversVsPreviousDay = []health.ExplanationMover{}
	}
	if e.MoversVsBaseline == nil {
		e.MoversVsBaseline = []health.ExplanationMover{}
	}
	if e.Components == nil {
		e.Components = []health.ExplanationComponent{}
	}
	if e.Steps.Caps == nil {
		e.Steps.Caps = []health.ExplanationCap{}
	}
	if err := health.VerifyReadinessExplanation(*e); err != nil {
		return nil, err
	}
	return e, nil
}

// readinessExplanationEnabled reports the per-tenant switch (default off).
func (s *DB) readinessExplanationEnabled() bool {
	return getSettingBool(s, readinessExplanationSetting, false)
}

// readinessHistoryDecisions evaluates the history reader for every date of
// [from, through] that has source data, with the input assembly of the
// readiness history chart.
func (s *DB) readinessHistoryDecisions(ctx context.Context, from, through string, nightMode bool) ([]readinessMacroRow, error) {
	if !nightMode {
		hrvMap, rhrMap, sleepMap, err := s.readinessSourceMaps(ctx, subtractDays(from, readinessHistoryWindowDays), through)
		if err != nil {
			return nil, err
		}
		dateSet := map[string]bool{}
		for _, m := range []map[string]float64{hrvMap, rhrMap, sleepMap} {
			for d := range m {
				if d >= from && d <= through {
					dateSet[d] = true
				}
			}
		}
		dates := make([]string, 0, len(dateSet))
		for d := range dateSet {
			dates = append(dates, d)
		}
		sort.Strings(dates)
		return s.readReadinessMacroRows(ctx, "history", legacyReadinessHistoryInputs(dates, hrvMap, rhrMap, sleepMap), "", "")
	}
	// Formula 5: sleep day series plus the night series, read once for the whole range.
	readFrom := subtractDays(from, readinessHistoryWindowDays)
	_, _, sleepMap, err := s.readinessSourceMaps(ctx, readFrom, through)
	if err != nil {
		return nil, err
	}
	nights, err := s.readinessNights(ctx, readFrom, through)
	if err != nil {
		return nil, err
	}
	dates := readinessNightDataDates(sleepMap, nights, from, through)
	return s.readReadinessMacroRows(ctx, "history", readinessHistoryInputs(dates, sleepMap, nights), "", "")
}

// legacyReadinessHistoryInputs is the day-series (formula 4) assembly kept for captured receipts and tests.
func legacyReadinessHistoryInputs(dates []string, hrvMap, rhrMap, sleepMap map[string]float64) []readinessScoreInput {
	window := readinessHistoryWindowDays
	inputs := make([]readinessScoreInput, 0, len(dates))
	for _, d := range dates {
		inputs = append(inputs, readinessScoreInput{Date: d,
			HRV:   calendarAlignedValues(hrvMap, d, window),
			RHR:   calendarAlignedValues(rhrMap, d, window),
			Sleep: calendarAlignedValues(sleepMap, d, window)})
	}
	return inputs
}

// explanationHistory is the history-reader decisions of [from, through]. With
// the night formula it evaluates the inputs the grid pass stored for those
// dates (stage 6в′; equal to the assembly from the source series), so the
// explanation no longer rereads 60 days of nights; without a stored row for
// every date it assembles them from the source series.
func (s *DB) explanationHistory(ctx context.Context, from, through string, nightMode bool) ([]readinessMacroRow, error) {
	if nightMode && !storedMorningReadDisabled {
		inputs, ok, err := s.storedReadinessHistoryInputs(ctx, from, through)
		if err == nil && ok {
			return s.readReadinessMacroRows(ctx, "history", inputs, "", "")
		}
		if err != nil {
			slog.Debug("stored readiness history unavailable", "from", from, "through", through, "error", err)
		}
	}
	return s.readinessHistoryDecisions(ctx, from, through, nightMode)
}

// buildMorningReadinessExplanation evaluates the macro for the morning input
// and the history decisions of the previous 30 dates, then builds the verified
// explanation. headline and finalIllness are the briefing's final context. loc is the tenant location used for as_of.
func (s *DB) buildMorningReadinessExplanation(ctx context.Context, in readinessScoreInput, headline, finalIllness string, loc *time.Location) (*health.ReadinessExplanation, error) {
	timings := StageTimingsFrom(ctx)
	end := timings.Track("explanation_macro")
	rows, err := s.readReadinessMacroRows(ctx, "morning", []readinessScoreInput{in}, headline, finalIllness)
	end()
	if err != nil {
		return nil, err
	}
	from, through := subtractDays(in.Date, 30), subtractDays(in.Date, 1)
	end = timings.Track("explanation_history")
	history, err := s.explanationHistory(ctx, from, through, in.NightMode)
	end()
	if err != nil {
		return nil, err
	}
	end = timings.Track("explanation_calc")
	calc, err := s.readReadinessExplanationCalc(ctx, rows[0], history)
	end()
	if err != nil {
		return nil, err
	}
	end = timings.Track("explanation_decisions")
	err = s.readReadinessExplanationDecisions(ctx, in, rows[0], calc)
	end()
	if err != nil {
		return nil, err
	}
	return buildReadinessExplanation(in, rows[0], time.Now().In(loc).Format(time.RFC3339), calc)
}

// attachReadinessExplanation fills resp.ReadinessExplanation when the tenant
// enabled it and the macro row evaluated in Go reproduces exactly the readiness
// the briefing displays (also when a published dbt decision supplied it).
// Otherwise the explanation is omitted and the reason logged at debug level.
func (s *DB) attachReadinessExplanation(ctx context.Context, resp *health.BriefingResponse, data *health.RawMetrics, source string) {
	if resp == nil || data == nil || !s.readinessExplanationEnabled() {
		return
	}
	omit := func(reason string, err error) {
		slog.Debug("readiness explanation omitted", "reason", reason, "date", data.LastDate, "source", source, "error", err)
	}
	// The same final context the decision replay captures: the headline key and
	// the final illness classification the briefing applied its caps with.
	headline, finalIllness := "", ""
	if resp.Headline != nil {
		headline = resp.Headline.Key
	}
	if resp.IllnessSuspicion != nil {
		finalIllness = resp.IllnessSuspicion.Confidence
	}
	e, err := s.buildMorningReadinessExplanation(ctx, morningReadinessInput(data), headline, finalIllness, s.reportTZLocationContext(ctx))
	if err != nil {
		omit("build_failed", err)
		return
	}
	// A day without a score carries its status as the briefing cap reason
	// (formula 4); the explanation keeps it in Status and has no cap.
	wantCap := e.CapReason
	if e.Status == health.ExplanationStatusNoComponents || e.Status == health.ExplanationStatusInsufficientComponents {
		wantCap = e.Status
	}
	if e.RawScore != resp.ReadinessRawScore || e.Displayed != resp.ReadinessDisplayScore ||
		e.Confidence != resp.ReadinessConfidence || wantCap != resp.ReadinessCapReason {
		omit("displayed_readiness_mismatch", nil)
		return
	}
	resp.ReadinessExplanation = e
	resp.ReadinessExplanationKey = "readiness"
}
