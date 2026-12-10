package health

import (
	"fmt"
	"math"
)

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

func formatStressDetail(signals []HeadlineMetricDelta, ls LangStrings) string {
	parts := make([]string, 0, len(signals))
	for _, s := range signals {
		switch s.Metric {
		case "resting_heart_rate", "night_heart_rate":
			key := "headline_part_rhr"
			if s.Metric == "night_heart_rate" && ls["headline_part_night_hr"] != "" {
				key = "headline_part_night_hr"
			}
			parts = append(parts, fmt.Sprintf(ls[key],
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
		summaryKey := "rec_summary_fair_stress"
		if usesNightReadiness(resp) && ls[summaryKey+"_night"] != "" {
			summaryKey += "_night" // formula 5 reads the heart rate in sleep, not the resting heart rate
		}
		for i := range resp.Sections {
			if resp.Sections[i].Key == "recovery" && resp.Sections[i].Status == "good" {
				resp.Sections[i].Status = "fair"
				resp.Sections[i].Summary = ls[summaryKey]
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
	// A day without a score has nothing to cap and must not gain a band or a 0.
	if resp.ReadinessCapReason == ReadinessStatusNoComponents || resp.ReadinessCapReason == ReadinessStatusInsufficientComponents {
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
