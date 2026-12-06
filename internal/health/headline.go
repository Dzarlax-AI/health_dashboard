package health

import (
	"fmt"
	"math"
)

// Cross-metric stress thresholds — chosen with explicit research anchors.
//
// rhrEvolveAbsBpm (5 bpm) — Wearable HF decompensation 2025 (MDPI):
//
//	nocturnal RHR rise > 5 bpm doubled CV hospitalisation/mortality risk.
//	Below this delta the signal is dominated by device noise (Dial 2025).
//
// sleepDebtThresholdH (6.5 h) — sits below the AASM ≥ 7 h recommendation
//
//	(Watson 2015) but above the U-curve worst-case (< 5 h, Li 2025), which
//	gives a "functional debt" zone where additional autonomic stress
//	should not be ignored.
//
// hrvDepressedZ (-1.0) — 1 SD below personal baseline, matching the
//
//	dynamic threshold approach already used in scoreRecovery (and
//	recommended by Beattie 2024, Plews 2014).
//
// awakeFragmentedH (0.5 h) — same threshold used by scoreSleep for the
//
//	"consolidated sleep" bonus; > 30 min of nightly wake is the line
//	above which sleep stops being restorative.
//
// stressSignalsRequired (2) — multi-signal converging evidence rule
//
//	(Meeusen 2013, Plews 2014). One signal alone has too many benign
//	explanations (illness, alcohol, late workout); two or more
//	simultaneously is the recognised overreaching/early-illness pattern
//	(Mishra 2024, Persistent COVID changes 2025).
const (
	rhrElevateAbsBpm      = 5.0
	sleepDebtThresholdH   = 6.5
	hrvDepressedZ         = -1.0
	awakeFragmentedH      = 0.5
	stressSignalsRequired = 2
)

// computeHeadline picks the single most notable signal of the day.
// Priority:
//  1. Multi-signal stress (≥ 2 of: RHR↑, sleep↓, HRV↓, awake↑)
//  2. Sleep debt without other markers
//  3. Largest single |z-score| metric (positive or negative)
//
// Returns nil only when there is genuinely nothing notable AND not enough
// data to compute baselines.
func computeHeadline(d RawMetrics, ls LangStrings) *HeadlineSignal {
	stress, signals := detectStressSignals(d)
	if stress {
		return &HeadlineSignal{
			Key:      "stress",
			Severity: "warning",
			Title:    ls["headline_stress_title"],
			Detail:   formatStressDetail(signals, ls),
			Metrics:  signals,
		}
	}
	if h := detectSleepDebt(d, ls); h != nil {
		return h
	}
	return detectMaxDeviation(d, ls)
}

// headlineSeries holds the calendar-aligned inputs of the headline. Index 0
// is the LastDate day; a marker without a LastDate value cannot fire, so a
// days-old RHR, sleep or awake value never stands in for today.
type headlineSeries struct {
	rhr, hrv, sleep []*float64
	awake           *float64
}

func newHeadlineSeries(d RawMetrics) headlineSeries {
	out := headlineSeries{
		rhr:   alignedMetric(d, alignedWindowDays, d.RHR, func(r DailyHealthMetrics) *float64 { return r.RHR }),
		hrv:   alignedMetric(d, alignedWindowDays, d.HRV, func(r DailyHealthMetrics) *float64 { return r.HRV }),
		sleep: alignedMetric(d, alignedWindowDays, d.Sleep, func(r DailyHealthMetrics) *float64 { return r.Sleep }),
	}
	if nights := alignedSleepSeries(d, 1); len(nights) > 0 {
		out.awake = nights[0].Awake
	}
	return out
}

// todaySleep is the LastDate night's duration, or 0 when it is missing.
func (h headlineSeries) todaySleep() float64 {
	if len(h.sleep) == 0 || h.sleep[0] == nil {
		return 0
	}
	return *h.sleep[0]
}

// detectStressSignals returns (true, deltas) iff ≥2 of the stress markers
// are present on the LastDate day. The returned deltas describe each
// contributing metric (with z-score where the baseline supports it).
func detectStressSignals(d RawMetrics) (bool, []HeadlineMetricDelta) {
	h := newHeadlineSeries(d)
	var signals []HeadlineMetricDelta

	// RHR: ≥ +5 bpm above baseline (MDPI HF 2025)
	if delta, ok := alignedDelta(h.rhr, "resting_heart_rate", "bpm"); ok {
		if delta.DeltaAbs >= rhrElevateAbsBpm {
			signals = append(signals, delta)
		}
	}

	// Sleep: today < 6.5h (functional debt zone, absolute threshold per Watson 2015).
	// The signal fires from the absolute value alone; baseline-relative fields
	// are only populated when there's enough history to compute them, so we
	// don't ship a delta with a fake `baseline=0`.
	if today := h.todaySleep(); today > 0 && today < sleepDebtThresholdH {
		delta := HeadlineMetricDelta{
			Metric: "sleep_total",
			Value:  today,
			Unit:   "h",
		}
		if md, ok := alignedDelta(h.sleep, "sleep_total", "h"); ok {
			delta = md
		}
		signals = append(signals, delta)
	}

	// HRV: z-score ≤ -1 (1 SD below personal baseline)
	if delta, ok := alignedDelta(h.hrv, "heart_rate_variability", "ms"); ok {
		if delta.ZScore <= hrvDepressedZ {
			// HRV depression sign is "low value vs baseline" — DeltaAbs is
			// already negative; we keep the sign so the UI can show "−5 ms".
			signals = append(signals, delta)
		}
	}

	// Awake: > 0.5h fragmented sleep on the LastDate night. awakeFragmentedH
	// here is a clinical threshold, not a personal baseline — we keep
	// Baseline at zero rather than misrepresent the threshold as the user's
	// "norm".
	if h.awake != nil && *h.awake > awakeFragmentedH {
		signals = append(signals, HeadlineMetricDelta{
			Metric: "sleep_awake",
			Value:  *h.awake,
			Unit:   "h",
		})
	}

	return len(signals) >= stressSignalsRequired, signals
}

// detectSleepDebt fires when the LastDate night is short but other markers
// are normal: caller can then highlight just sleep without the multi-signal
// stress wording.
func detectSleepDebt(d RawMetrics, ls LangStrings) *HeadlineSignal {
	h := newHeadlineSeries(d)
	today := h.todaySleep()
	if today <= 0 || today >= sleepDebtThresholdH {
		return nil
	}
	// Same guard as in detectStressSignals: emit a baseline-relative delta
	// only when there's enough history to compute one, otherwise fall back
	// to a Value-only delta so we don't ship zero-baseline garbage.
	delta := HeadlineMetricDelta{
		Metric: "sleep_total",
		Value:  today,
		Unit:   "h",
	}
	if md, ok := alignedDelta(h.sleep, "sleep_total", "h"); ok {
		delta = md
	}
	return &HeadlineSignal{
		Key:      "sleep_debt",
		Severity: "warning",
		Title:    ls["headline_sleep_debt_title"],
		Detail:   fmt.Sprintf(ls["headline_sleep_debt_detail"], FormatHoursLS(today, ls)),
		Metrics:  []HeadlineMetricDelta{delta},
	}
}

// detectMaxDeviation surfaces the single metric with the largest |z-score|.
// Used when nothing rises to "stress"/"sleep_debt" — keeps the briefing
// focused on the one number that deviates most from the user's normal.
//
// A candidate must be both meaningful and plausible before it can become the
// day's headline:
//   - |z| ≥ headlineMinAbsZ and the absolute change clears a per-metric
//     floor (device noise and ordinary day-to-day wobble are not news);
//   - the change versus the usual level and versus the previous day stays
//     inside a per-metric physiological bound. A −22% resting-heart-rate
//     drop overnight is far more likely a source or window artifact than a
//     real change, so it never becomes the change of the day.
//
// When an implausible candidate was the only notable one, no headline is
// returned rather than a "stable" claim the data cannot support.
func detectMaxDeviation(d RawMetrics, ls LangStrings) *HeadlineSignal {
	h := newHeadlineSeries(d)
	candidates := []struct {
		name string
		unit string
		vals []*float64
	}{
		{"heart_rate_variability", "ms", h.hrv},
		{"resting_heart_rate", "bpm", h.rhr},
		{"sleep_total", "h", h.sleep},
	}

	var best HeadlineMetricDelta
	bestKey := ""
	bestAbsZ := 0.0
	evaluated := false // becomes true the moment any candidate produces a valid delta
	rejectedImplausible := false
	for _, c := range candidates {
		delta, ok := alignedDelta(c.vals, c.name, c.unit)
		if !ok {
			continue
		}
		evaluated = true
		if !headlineDeviationPlausible(delta, previousAlignedValue(c.vals)) {
			// Independent of the z-score: a flat usual level has zero
			// variance (z = 0) yet a 60 → 44 bpm fall is still a
			// measurement the data cannot call "stable".
			rejectedImplausible = true
			continue
		}
		if !headlineDeviationMeaningful(delta) {
			continue
		}
		// Pick the metric with the largest deviation from baseline regardless
		// of direction. The "good vs bad" classification (severity = positive
		// vs warning) happens below using per-metric semantics — here we just
		// rank by magnitude of |z-score|.
		absZ := math.Abs(delta.ZScore)
		if absZ > bestAbsZ {
			bestAbsZ = absZ
			best = delta
			if delta.ZScore > 0 {
				bestKey = "above_baseline"
			} else {
				bestKey = "below_baseline"
			}
		}
	}

	if !evaluated {
		// No candidate had enough history to compute a baseline at all —
		// don't fabricate a "stable" verdict from the absence of evidence.
		return nil
	}
	if bestKey == "" {
		if rejectedImplausible {
			// The only notable change is not believable; say nothing rather
			// than claim either a change or a stable day.
			return nil
		}
		// Nothing meaningfully deviates → "stable" headline (positive framing).
		return &HeadlineSignal{
			Key:      "stable",
			Severity: "info",
			Title:    ls["headline_stable_title"],
			Detail:   ls["headline_stable_detail"],
		}
	}

	severity := "info"
	if bestAbsZ >= 1.5 {
		severity = "warning"
	}
	if (best.Metric == "heart_rate_variability" && best.ZScore > 0) ||
		(best.Metric == "resting_heart_rate" && best.ZScore < 0) ||
		(best.Metric == "sleep_total" && best.ZScore > 0) {
		severity = "positive"
	}

	titleKey := "headline_dev_" + best.Metric + "_" + bestKey
	if _, ok := ls[titleKey]; !ok {
		titleKey = "headline_dev_generic"
	}
	return &HeadlineSignal{
		Key:      "single_deviation",
		Severity: severity,
		Title:    ls[titleKey],
		Detail:   formatDeviationDetail(best, severity, ls),
		Metrics:  []HeadlineMetricDelta{best},
	}
}

// headlineMinAbsZ is the smallest standardized change worth a headline.
// The previous 0.5 SD threshold surfaced ordinary day-to-day noise.
const headlineMinAbsZ = 1.0

// headlineMetricBounds holds per-metric significance floors and
// physiological plausibility bounds for the single-deviation headline.
//   - minAbs: smallest absolute change worth telling a person about.
//   - maxPctVsUsual / maxPctDayOverDay: largest believable relative change
//     against the usual level and against the previous day. Larger jumps
//     are treated as measurement artifacts (source switch, partial window).
var headlineMetricBounds = map[string]struct {
	minAbs, maxPctVsUsual, maxPctDayOverDay float64
}{
	// Resting heart rate is stable night to night; a ±15% swing (about
	// 10 bpm) without other markers is almost always an artifact.
	"resting_heart_rate": {minAbs: 3, maxPctVsUsual: 15, maxPctDayOverDay: 15},
	// HRV is noisy: allow larger swings, but not a near-doubling or halving.
	"heart_rate_variability": {minAbs: 5, maxPctVsUsual: 60, maxPctDayOverDay: 70},
	// Sleep legitimately varies a lot; require at least 30 minutes and
	// reject records under a third or over double the usual night.
	"sleep_total": {minAbs: 0.5, maxPctVsUsual: 100, maxPctDayOverDay: 150},
}

func headlineDeviationMeaningful(delta HeadlineMetricDelta) bool {
	if math.Abs(delta.ZScore) < headlineMinAbsZ {
		return false
	}
	bounds, ok := headlineMetricBounds[delta.Metric]
	return !ok || math.Abs(delta.DeltaAbs) >= bounds.minAbs
}

func headlineDeviationPlausible(delta HeadlineMetricDelta, previous float64) bool {
	bounds, ok := headlineMetricBounds[delta.Metric]
	if !ok {
		return true
	}
	if delta.Metric == "sleep_total" && delta.Baseline > 0 && delta.Value < delta.Baseline/3 {
		return false
	}
	if math.IsNaN(delta.DeltaPct) || math.IsInf(delta.DeltaPct, 0) || math.Abs(delta.DeltaPct) > bounds.maxPctVsUsual {
		return false
	}
	if previous > 0 && math.Abs(pctChange(delta.Value, previous)) > bounds.maxPctDayOverDay {
		return false
	}
	return true
}

// previousAlignedValue is the value of the calendar day before LastDate, or 0.
func previousAlignedValue(vals []*float64) float64 {
	if len(vals) < 2 || vals[1] == nil || *vals[1] <= 0 {
		return 0
	}
	return *vals[1]
}

func formatStressDetail(signals []HeadlineMetricDelta, ls LangStrings) string {
	parts := make([]string, 0, len(signals))
	for _, s := range signals {
		switch s.Metric {
		case "resting_heart_rate":
			parts = append(parts, fmt.Sprintf(ls["headline_part_rhr"],
				math.Round(s.Value), math.Round(s.DeltaAbs)))
		case "heart_rate_variability":
			parts = append(parts, fmt.Sprintf(ls["headline_part_hrv"], math.Round(s.Value)))
		case "sleep_total":
			parts = append(parts, fmt.Sprintf(ls["headline_part_sleep"], FormatHoursLS(s.Value, ls)))
		case "sleep_awake":
			parts = append(parts, fmt.Sprintf(ls["headline_part_awake"], FormatHoursLS(s.Value, ls)))
		}
	}
	return fmt.Sprintf(ls["headline_stress_detail"], joinComma(parts))
}

// formatHeadlineValue renders a headline metric for people: whole bpm and
// ms, sleep as hours and minutes.
func formatHeadlineValue(value float64, unit string, ls LangStrings) string {
	switch unit {
	case "h":
		return FormatHoursLS(value, ls)
	case "ms":
		return fmt.Sprintf("%.0f %s", math.Round(value), ls["unit_ms"])
	case "bpm":
		return fmt.Sprintf("%.0f %s", math.Round(value), ls["unit_bpm"])
	default:
		return fmt.Sprintf("%.0f", math.Round(value))
	}
}

// formatDeviationDetail says what changed against the usual level and ends
// with what to do about it.
func formatDeviationDetail(d HeadlineMetricDelta, severity string, ls LangStrings) string {
	detail := fmt.Sprintf(ls["headline_dev_detail"],
		formatHeadlineValue(d.Value, d.Unit, ls), formatHeadlineValue(d.Baseline, d.Unit, ls))
	if action := ls["headline_dev_action_"+severity]; action != "" {
		detail += " " + action
	}
	return detail
}

func joinComma(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ", "
		}
		out += p
	}
	return out
}

// applyCoherencePass enforces converging-evidence consistency between the
// headline and the section statuses. When a stress headline fires, a "good"
// recovery section is downgraded to "fair" and a separate explanatory note
// is attached, so the dashboard doesn't simultaneously say "stress" up top
// and "great recovery" below.
func applyCoherencePass(resp *BriefingResponse, ls LangStrings) {
	if resp.Headline == nil {
		return
	}
	switch resp.Headline.Key {
	case "stress":
		// Downgrade good Recovery to fair, with note explaining why.
		for i := range resp.Sections {
			if resp.Sections[i].Key == "recovery" && resp.Sections[i].Status == "good" {
				resp.Sections[i].Status = "fair"
				resp.Sections[i].Summary = ls["rec_summary_fair_stress"]
			}
		}
		// Cap readiness label at "fair" — per Meeusen 2013 / Plews 2014,
		// converging stress markers contradict an "Optimal" verdict even if
		// the numeric score from any single component looks fine.
		if resp.ReadinessScore > 65 {
			applyReadinessResponseCap(resp, 65, ReadinessConfidenceProvisional, "stress_headline", ls)
		}
	case "sleep_debt":
		// Sleep < 6.5h alone shouldn't push readiness over 65 (Watson 2015,
		// Walker 2017): one good HRV/RHR night doesn't pay off slept-debt.
		if resp.ReadinessScore > 65 {
			applyReadinessResponseCap(resp, 65, ReadinessConfidenceProvisional, "sleep_debt_headline", ls)
		}
	}
}

func applyReadinessResponseCap(resp *BriefingResponse, maxScore int, confidence, reason string, ls LangStrings) {
	if resp == nil {
		return
	}
	if resp.ReadinessRawScore == 0 {
		resp.ReadinessRawScore = resp.ReadinessScore
	}
	if resp.ReadinessScore > maxScore {
		resp.ReadinessScore = maxScore
	}
	resp.ReadinessDisplayScore = resp.ReadinessScore
	resp.ReadinessBand = ReadinessBand(resp.ReadinessScore)
	resp.ReadinessLabel, resp.ReadinessTip = readinessLabelTip(resp.ReadinessScore, ls)
	resp.RecoveryPct = resp.ReadinessScore
	resp.ReadinessToday = resp.ReadinessScore
	resp.ReadinessTodayBand = resp.ReadinessBand
	resp.ReadinessTodayLabel = resp.ReadinessLabel
	if readinessConfidenceRank(confidence) > readinessConfidenceRank(resp.ReadinessConfidence) {
		resp.ReadinessConfidence = confidence
	}
	if readinessCapReasonRank(reason) > readinessCapReasonRank(resp.ReadinessCapReason) {
		resp.ReadinessCapReason = reason
	}
	updateReadinessServing(resp)
}
