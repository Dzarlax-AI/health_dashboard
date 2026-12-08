package storage

// The Go arithmetic that readiness_explanation_v1 replaced, kept as the parity
// oracle. Nothing outside tests may call it.

import (
	"math"
	"sort"

	"health-receiver/internal/health"
)

const (
	explanationWeightHRV   = 0.40
	explanationWeightRHR   = 0.25
	explanationWeightSleep = 0.35
)

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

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
			{Key: "clip_adjustment", Z: derefFloat(r.SleepZClipped) - derefFloat(r.SleepZRaw), Coefficient: 1},
			{Key: "duration_penalty", Z: derefFloat(r.SleepDurationPenalty), Coefficient: 1},
			{Key: "variability_penalty", Z: derefFloat(r.SleepVariabilityPenalty), Coefficient: 1},
		}, explanationWeightSleep, r.SleepContribution)
		components[len(components)-1].ZRaw, components[len(components)-1].ZClipped = r.SleepZRaw, r.SleepZClipped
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
			Reason: *r.EvidenceReason, Before: derefInt(r.Raw), After: *r.AfterEvidence})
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
			Reason: r.CapReason, Limit: &limit, Before: *r.AfterQuality, After: derefInt(r.Display)})
	}
	return caps
}

// explanationDay is one history-reader decision reduced to what a comparison needs.
type explanationDay struct {
	Date      string
	Displayed int
	Points    map[string]float64
}

func explanationDayOf(r readinessMacroRow) explanationDay {
	d := explanationDay{Date: r.Date, Displayed: derefInt(r.Display), Points: map[string]float64{}}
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

// oracleExplanationCalc is the old buildReadinessExplanation arithmetic for a
// morning row r, the history decisions and the dates of the comparison window.
func oracleExplanationCalc(r readinessMacroRow, history []readinessMacroRow) *readinessExplanationCalc {
	through := subtractDays(r.Date, 1)
	var previous *explanationDay
	days := make([]explanationDay, 0, len(history))
	for _, h := range history {
		if h.Date < subtractDays(r.Date, 30) || h.Date > through {
			continue
		}
		d := explanationDayOf(h)
		days = append(days, d)
		if h.Date == through {
			previous = &d
		}
	}
	// No score (formula 4): the macro has no pre-clip value and the call reads it as 0.
	pre := 0.0
	if r.Raw != nil && *r.Denominator != 0 {
		pre = 70 + 15**r.Numerator / *r.Denominator
	}
	clipped := math.Min(100, math.Max(0, pre))
	calc := &readinessExplanationCalc{Intercept: 70, Scale: 15, Clip: [2]float64{0, 100}, PreClip: pre, Clipped: clipped,
		Rounded: int(math.Floor(clipped + 0.5)), Components: explanationComponents(r), Caps: explanationCaps(r, "morning")}
	if previous != nil {
		calc.PreviousDay = explanationPreviousDay(*previous)
	}
	calc.Baseline = explanationBaseline(days, subtractDays(r.Date, 30), through)
	calc.MoversVsPreviousDay = explanationMovers(calc.PreviousDay, calc.Components, calc.Caps, derefInt(r.Display))
	calc.MoversVsBaseline = explanationMovers(calc.Baseline, calc.Components, calc.Caps, derefInt(r.Display))
	return calc
}
