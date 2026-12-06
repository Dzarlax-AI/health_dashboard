package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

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
	rhr_n,rhr_today,rhr_recent,rhr_base,rhr_sd,
	sleep_n,sleep_today,sleep_recent,sleep_base,sleep_sd,sleep_recent_sd,
	sleep_duration_penalty::float8,sleep_variability_penalty::float8,
	hrv_current_ms,hrv_recent7_mean_ms,hrv_baseline_mean_ms,hrv_baseline_sd_ms,hrv_z_today,hrv_z_trend,
	(select encode(sha256(convert_to(jsonb_build_array($3::integer,
		jsonb_build_object('reader',$2::text,'effective',e.input))::text,'UTF8')),'hex')
	 from jsonb_array_elements($1::jsonb) e(input) where e.input->>'Date'=scores.target_date)
	from scores order by target_date`

// readinessExplainScoresSQL is readinessScoresSQL with the final briefing
// context: $4 is the headline key and $5 the final illness confidence, merged
// with the evidence illness exactly as the decision replay does (high over
// moderate over the evidence value). readinessScoresSQL itself is unchanged.
var readinessExplainScoresSQL = func() string {
	const from = `"Illness" as illness, ''::text as headline,`
	const to = `case when 'high' in ("Illness",$5::text) then 'high' when 'moderate' in ("Illness",$5::text) then 'moderate'
		else "Illness" end as illness, $4::text as headline,`
	if strings.Count(readinessScoresSQL, from) != 1 {
		panic("readinessScoresSQL no longer has the headline/illness projection the explanation builder rewrites")
	}
	return strings.Replace(readinessScoresSQL, from, to, 1)
}()

// readinessMacroRow is one readiness_score_v1 output row with the additive
// explanation columns. Nullable columns are pointers.
type readinessMacroRow struct {
	Date                                           string
	Status                                         string
	Raw, Display                                   int
	Band, Confidence, CapReason                    string
	HRVContribution, RHRContribution               *float64
	SleepContribution                              *float64
	HRVSkip, RHRSkip, SleepSkip                    *string
	Numerator, Denominator                         *float64
	EvidenceReason                                 *string
	AfterEvidence, AfterQuality                    *int
	LowSleepQuality                                *bool
	RHRZ, SleepZ                                   *float64
	RHRN                                           int64
	RHRToday, RHRRecent, RHRBase, RHRSD            *float64
	SleepN                                         int64
	SleepToday, SleepRecent, SleepBase             *float64
	SleepSD, SleepRecentSD                         *float64
	SleepDurationPenalty, SleepVariabilityPenalty  *float64
	HRVCurrent, HRVRecent7, HRVBaseMean, HRVBaseSD *float64
	HRVZToday, HRVZTrend                           *float64
	InputHash                                      *string
}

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
	rows, err := s.pool.Query(ctx, readinessExplainScoresSQL+readinessExplainResultSQL, json.RawMessage(payload), reader, ScoreVersion, headline, finalIllness)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]readinessMacroRow, 0, len(inputs))
	for rows.Next() {
		var r readinessMacroRow
		if err := rows.Scan(&r.Date, &r.Status, &r.Raw, &r.Display, &r.Band, &r.Confidence, &r.CapReason,
			&r.HRVContribution, &r.RHRContribution, &r.SleepContribution,
			&r.HRVSkip, &r.RHRSkip, &r.SleepSkip,
			&r.Numerator, &r.Denominator, &r.EvidenceReason, &r.AfterEvidence, &r.AfterQuality, &r.LowSleepQuality,
			&r.RHRZ, &r.SleepZ,
			&r.RHRN, &r.RHRToday, &r.RHRRecent, &r.RHRBase, &r.RHRSD,
			&r.SleepN, &r.SleepToday, &r.SleepRecent, &r.SleepBase, &r.SleepSD, &r.SleepRecentSD,
			&r.SleepDurationPenalty, &r.SleepVariabilityPenalty,
			&r.HRVCurrent, &r.HRVRecent7, &r.HRVBaseMean, &r.HRVBaseSD, &r.HRVZToday, &r.HRVZTrend,
			&r.InputHash); err != nil {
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

const (
	explanationWeightHRV   = 0.40
	explanationWeightRHR   = 0.25
	explanationWeightSleep = 0.35
)

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// explanationZ is the macro's standardised distance: 0 for a flat baseline.
func explanationZ(value, base, sd *float64) float64 {
	if value == nil || base == nil || sd == nil || *sd < 1e-9 {
		return 0
	}
	return (*value - *base) / *sd
}

// explanationComponents lists the components that contributed to the row, in the
// fixed order hrv, rhr, sleep. A component is present exactly when the macro
// produced its contribution.
func explanationComponents(r readinessMacroRow) []health.ExplanationComponent {
	components := []health.ExplanationComponent{}
	den := derefFloat(r.Denominator)
	add := func(key string, z float64, terms []health.ExplanationZTerm, weight float64, contribution *float64) {
		if contribution == nil {
			return
		}
		weightEffective := 0.0
		points := 0.0
		if den != 0 {
			weightEffective = weight / den
			points = 15 * z * weightEffective
		}
		components = append(components, health.ExplanationComponent{
			Key: key, Z: z, ZTerms: terms, WeightNominal: weight, WeightEffective: weightEffective,
			Contribution: *contribution, Points: points,
		})
	}
	if r.HRVContribution != nil {
		zt, ztr := derefFloat(r.HRVZToday), derefFloat(r.HRVZTrend)
		add("hrv", 0.6*zt+0.4*ztr, []health.ExplanationZTerm{
			{Key: "today_vs_baseline", Z: zt, Coefficient: 0.6},
			{Key: "recent7_vs_baseline", Z: ztr, Coefficient: 0.4},
		}, explanationWeightHRV, r.HRVContribution)
	}
	if r.RHRContribution != nil {
		zt, ztr := explanationZ(r.RHRToday, r.RHRBase, r.RHRSD), explanationZ(r.RHRRecent, r.RHRBase, r.RHRSD)
		add("rhr", derefFloat(r.RHRZ), []health.ExplanationZTerm{
			{Key: "today_vs_baseline", Z: zt, Coefficient: -0.6},
			{Key: "recent7_vs_baseline", Z: ztr, Coefficient: -0.4},
		}, explanationWeightRHR, r.RHRContribution)
	}
	if r.SleepContribution != nil {
		zt, ztr := explanationZ(r.SleepToday, r.SleepBase, r.SleepSD), explanationZ(r.SleepRecent, r.SleepBase, r.SleepSD)
		add("sleep", derefFloat(r.SleepZ), []health.ExplanationZTerm{
			{Key: "today_vs_baseline", Z: zt, Coefficient: 0.6},
			{Key: "recent7_vs_baseline", Z: ztr, Coefficient: 0.4},
			{Key: "duration_penalty", Z: derefFloat(r.SleepDurationPenalty), Coefficient: 1},
			{Key: "variability_penalty", Z: derefFloat(r.SleepVariabilityPenalty), Coefficient: 1},
		}, explanationWeightSleep, r.SleepContribution)
	}
	return components
}

// explanationCaps lists the morning cap stages whose condition holds, in the
// order evidence, sleep_quality, ceiling. Non-morning rows have none.
func explanationCaps(r readinessMacroRow, reader string) []health.ExplanationCap {
	caps := []health.ExplanationCap{}
	if reader != "morning" {
		return caps
	}
	if r.EvidenceReason != nil && r.AfterEvidence != nil {
		caps = append(caps, health.ExplanationCap{Stage: health.ExplanationCapStageEvidence,
			Reason: *r.EvidenceReason, Before: r.Raw, After: *r.AfterEvidence})
	}
	if r.LowSleepQuality != nil && *r.LowSleepQuality && r.AfterEvidence != nil && r.AfterQuality != nil {
		caps = append(caps, health.ExplanationCap{Stage: health.ExplanationCapStageSleepQuality,
			Reason: "sleep_quality_low", Before: *r.AfterEvidence, After: *r.AfterQuality})
	}
	if r.CapReason != "" && r.AfterQuality != nil {
		limit := 65
		if r.CapReason == "illness_suspicion_high" {
			limit = 45
		}
		caps = append(caps, health.ExplanationCap{Stage: health.ExplanationCapStageCeiling,
			Reason: r.CapReason, Limit: &limit, Before: *r.AfterQuality, After: r.Display})
	}
	return caps
}

func explanationBaselines(in readinessScoreInput, r readinessMacroRow) []health.ExplanationBaseline {
	one := func(key string, total int, center, spread *float64) health.ExplanationBaseline {
		b := health.ExplanationBaseline{Key: key, Window: "days_8_30"}
		switch {
		case total < 9:
			b.State, b.N = "insufficient_observations", total
		default:
			b.N = total - 7
			b.Center, b.Spread = center, spread
			b.State = "valid"
			if spread != nil && *spread < 1e-9 {
				b.State = "zero_spread"
			}
		}
		return b
	}
	return []health.ExplanationBaseline{
		one("hrv", len(in.HRV), r.HRVBaseMean, r.HRVBaseSD),
		one("rhr", int(r.RHRN), r.RHRBase, r.RHRSD),
		one("sleep", int(r.SleepN), r.SleepBase, r.SleepSD),
	}
}

func explanationInputs(in readinessScoreInput, r readinessMacroRow) []health.ExplanationInput {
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
			health.ExplanationInput{Key: "sleep_today_h", Value: value(r.SleepToday), Unit: "h", Window: "same_day", N: 1},
			health.ExplanationInput{Key: "sleep_recent7_mean_h", Value: value(r.SleepRecent), Unit: "h", Window: "7d", N: recentN(int(r.SleepN))},
			health.ExplanationInput{Key: "sleep_recent7_sd_h", Value: value(r.SleepRecentSD), Unit: "h", Window: "7d", N: recentN(int(r.SleepN))})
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

// explanationDay is one history-reader decision reduced to what a comparison needs.
type explanationDay struct {
	Date      string
	Displayed int
	Points    map[string]float64
}

func explanationDayOf(r readinessMacroRow) explanationDay {
	d := explanationDay{Date: r.Date, Displayed: r.Display, Points: map[string]float64{}}
	for _, c := range explanationComponents(r) {
		d.Points[c.Key] = c.Points
	}
	return d
}

var explanationComponentOrder = []string{"hrv", "rhr", "sleep"}

// explanationPreviousDay is the comparison with the history decision of the
// previous date. History rows have no caps.
func explanationPreviousDay(d explanationDay) *health.ExplanationComparison {
	cmp := &health.ExplanationComparison{Date: d.Date, Displayed: d.Displayed,
		Components: []health.ExplanationPoints{}, Caps: []health.ExplanationCapEffect{}}
	for _, key := range explanationComponentOrder {
		if p, ok := d.Points[key]; ok {
			cmp.Components = append(cmp.Components, health.ExplanationPoints{Key: key, Points: p})
		}
	}
	return cmp
}

// explanationBaseline averages the history decisions of the window. An absent
// component counts as 0 in the mean; a component's N is the days it was present.
func explanationBaseline(days []explanationDay, from, through string) *health.ExplanationComparison {
	if len(days) == 0 {
		return nil
	}
	cmp := &health.ExplanationComparison{WindowFrom: from, WindowThrough: through, N: len(days),
		Components: []health.ExplanationPoints{}, Caps: []health.ExplanationCapEffect{}}
	var displayed float64
	sums, present := map[string]float64{}, map[string]int{}
	for _, d := range days {
		displayed += float64(d.Displayed)
		for key, p := range d.Points {
			sums[key] += p
			present[key]++
		}
	}
	cmp.Displayed = int(math.Floor(displayed/float64(len(days)) + 0.5))
	for _, key := range explanationComponentOrder {
		if present[key] > 0 {
			cmp.Components = append(cmp.Components, health.ExplanationPoints{Key: key,
				Points: sums[key] / float64(len(days)), N: present[key]})
		}
	}
	return cmp
}

// explanationMovers attributes the change against a comparison, per component
// and per cap reason, ordered by |delta| descending with the residual last.
func explanationMovers(cmp *health.ExplanationComparison, components []health.ExplanationComponent,
	caps []health.ExplanationCap, displayed int) []health.ExplanationMover {
	if cmp == nil {
		return []health.ExplanationMover{}
	}
	today := map[string]float64{}
	for _, c := range components {
		today[c.Key] = c.Points
	}
	before := map[string]float64{}
	for _, p := range cmp.Components {
		before[p.Key] = p.Points
	}
	effectToday := health.ExplanationCapEffects(caps)
	effectBefore := map[string]float64{}
	for _, c := range cmp.Caps {
		effectBefore[c.Reason] += c.Effect
	}
	var movers []health.ExplanationMover
	var sum float64
	for _, key := range explanationComponentOrder {
		t, inToday := today[key]
		b, inBefore := before[key]
		if !inToday && !inBefore {
			continue
		}
		m := health.ExplanationMover{Kind: health.ExplanationMoverComponent, Key: key, DeltaPoints: t - b}
		if !inToday {
			m.Note = health.ExplanationNoteAbsentToday
		} else if !inBefore {
			m.Note = health.ExplanationNoteAbsentBefore
		}
		movers = append(movers, m)
		sum += m.DeltaPoints
	}
	reasons := map[string]bool{}
	for r := range effectToday {
		reasons[r] = true
	}
	for r := range effectBefore {
		reasons[r] = true
	}
	ordered := make([]string, 0, len(reasons))
	for r := range reasons {
		ordered = append(ordered, r)
	}
	sort.Strings(ordered)
	for _, r := range ordered {
		m := health.ExplanationMover{Kind: health.ExplanationMoverCap, Key: r, DeltaPoints: effectToday[r] - effectBefore[r]}
		movers = append(movers, m)
		sum += m.DeltaPoints
	}
	sort.SliceStable(movers, func(i, j int) bool {
		return math.Abs(movers[i].DeltaPoints) > math.Abs(movers[j].DeltaPoints)
	})
	return append(movers, health.ExplanationMover{Kind: health.ExplanationMoverResidual,
		Key: health.ExplanationResidualKey, DeltaPoints: float64(displayed-cmp.Displayed) - sum})
}

// buildReadinessExplanation builds the explanation of one morning macro row.
// previous is the history decision of the previous date (nil when absent) and
// window the history decisions of the 30 previous dates. The result is
// verified with health.VerifyReadinessExplanation; an error means the macro row
// does not reproduce a displayable explanation and none must be shown.
func buildReadinessExplanation(in readinessScoreInput, r readinessMacroRow, asOf string,
	previous *explanationDay, window []explanationDay, windowFrom, windowThrough string) (*health.ReadinessExplanation, error) {
	if r.Numerator == nil || r.Denominator == nil || r.InputHash == nil {
		return nil, fmt.Errorf("readiness macro row is not captured")
	}
	e := &health.ReadinessExplanation{
		Status: r.Status, Date: r.Date, Reader: "morning", AsOf: asOf, FormulaVersion: ScoreVersion,
		InputHash:  *r.InputHash,
		Inputs:     explanationInputs(in, r),
		Baselines:  explanationBaselines(in, r),
		Components: explanationComponents(r),
		RawScore:   r.Raw, Displayed: r.Display, Band: r.Band, Confidence: r.Confidence, CapReason: r.CapReason,
		Limitations: []health.ExplanationLimitation{},
	}
	pre := 70.0
	if *r.Denominator != 0 {
		pre = 70 + 15**r.Numerator / *r.Denominator
	}
	clipped := math.Min(100, math.Max(0, pre))
	e.Steps = health.ExplanationSteps{Intercept: 70, Scale: 15, Numerator: *r.Numerator, Denominator: *r.Denominator,
		PreClip: pre, Clip: [2]float64{0, 100}, Clipped: clipped, Rounded: int(math.Floor(clipped + 0.5)),
		Caps: explanationCaps(r, "morning")}

	if previous != nil {
		e.PreviousDay = explanationPreviousDay(*previous)
	} else {
		e.Limitations = append(e.Limitations, health.ExplanationLimitation{Code: "previous_day_unavailable"})
	}
	e.Baseline = explanationBaseline(window, windowFrom, windowThrough)
	if e.Baseline == nil {
		e.Limitations = append(e.Limitations, health.ExplanationLimitation{Code: "baseline_unavailable"})
	}
	e.Limitations = append(e.Limitations, explanationLimitations(r)...)
	e.MoversVsPreviousDay = explanationMovers(e.PreviousDay, e.Components, e.Steps.Caps, e.Displayed)
	e.MoversVsBaseline = explanationMovers(e.Baseline, e.Components, e.Steps.Caps, e.Displayed)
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
func (s *DB) readinessHistoryDecisions(ctx context.Context, from, through string) ([]readinessMacroRow, error) {
	hrvMap, rhrMap, sleepMap, err := s.readinessSourceMaps(ctx, subtractDays(from, readinessHistoryWindowDays), through)
	if err != nil {
		return nil, err
	}
	if s.comparisonSleep != nil {
		// Under a sleep rollout the comparisons take each date's sleep from the
		// path that answers it (served, projection or legacy), as the chart does.
		if err := s.overlayServedSleep(ctx, *s.comparisonSleep, sleepMap, subtractDays(from, readinessHistoryWindowDays), through); err != nil {
			return nil, err
		}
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
	return s.readReadinessMacroRows(ctx, "history", readinessHistoryInputs(dates, hrvMap, rhrMap, sleepMap), "", "")
}

// buildMorningReadinessExplanation evaluates the macro for the morning input
// and the history decisions of the previous 30 dates, then builds the verified
// explanation. headline and finalIllness are the briefing's final context. loc is the tenant location used for as_of.
func (s *DB) buildMorningReadinessExplanation(ctx context.Context, in readinessScoreInput, headline, finalIllness string, loc *time.Location) (*health.ReadinessExplanation, error) {
	rows, err := s.readReadinessMacroRows(ctx, "morning", []readinessScoreInput{in}, headline, finalIllness)
	if err != nil {
		return nil, err
	}
	from, through := subtractDays(in.Date, 30), subtractDays(in.Date, 1)
	history, err := s.readinessHistoryDecisions(ctx, from, through)
	if err != nil {
		return nil, err
	}
	var previous *explanationDay
	days := make([]explanationDay, 0, len(history))
	for _, h := range history {
		d := explanationDayOf(h)
		days = append(days, d)
		if h.Date == through {
			previous = &d
		}
	}
	return buildReadinessExplanation(in, rows[0], time.Now().In(loc).Format(time.RFC3339), previous, days, from, through)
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
	if e.RawScore != resp.ReadinessRawScore || e.Displayed != resp.ReadinessDisplayScore ||
		e.Confidence != resp.ReadinessConfidence || e.CapReason != resp.ReadinessCapReason {
		omit("displayed_readiness_mismatch", nil)
		return
	}
	resp.ReadinessExplanation = e
	resp.ReadinessExplanationKey = "readiness"
}
