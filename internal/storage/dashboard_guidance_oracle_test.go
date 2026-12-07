package storage

import (
	"strings"

	"health-receiver/internal/health"
)

// oracleReadinessRuleCap reports a readiness state held back by a rule (headline or
// illness cap) rather than by data still arriving, and the cap key naming the rule.
func oracleReadinessRuleCap(readiness *health.ReadinessServingState) (string, bool) {
	if readiness == nil || readiness.Status != health.ReadinessServingCapped {
		return "", false
	}
	switch readiness.Reason {
	case "missing_same_day_evidence", "hrv_provisional", "hrv_sparse", "rhr_missing_overnight_hr_available", "sleep_quality_low":
		return "", false
	case "stress_headline", "sleep_debt_headline", "illness_suspicion_high", "illness_suspicion_moderate":
		return readiness.Reason, true
	}
	return "generic", true
}

// The Go dashboard guidance resolver, kept as the oracle of the today_guidance_v1
// macro (today_guidance_sql_test.go). Serving evaluates the macro through
// (*DB).ResolveTodayGuidance; never call this from non-test code.

// ResolveDashboardTodayGuidance turns the final EnergyBank verdict and its
// confidence context into one conservative dashboard action. It never
// promotes an existing verdict.
func oracleResolveDashboardTodayGuidance(
	energy *health.EnergyBank,
	readiness *health.ReadinessServingState,
	illness *health.IllnessSuspicion,
	sleep *health.SleepQualityBreakdown,
	ls health.LangStrings,
) *health.DashboardTodayGuidance {
	if energy == nil || energy.ActionVerdict == "" {
		return nil
	}
	if ls == nil {
		ls = health.GetStrings("en")
	}

	action := energy.ActionVerdict
	confidence := health.ReadinessConfidenceFinal
	reason := energy.VerdictReason
	reasonLocked := false

	if illness != nil {
		switch illness.Confidence {
		case health.IllnessConfidenceHigh:
			action = oracleConservativeAction(action, "rest")
			confidence = health.ReadinessConfidenceLow
			reasonLocked = true
		case health.IllnessConfidenceModerate:
			action = oracleConservativeAction(action, "active_recovery")
			confidence = health.ReadinessConfidenceProvisional
			reasonLocked = true
		}
	}

	// Data-completeness states (readiness still arriving, sleep not final)
	// may cap the action, but they replace the reader-facing reason only when
	// they actually changed it. Otherwise the substantive EnergyBank reason
	// stays the main line: bookkeeping is never the day's headline.
	if !oracleReadinessSupportsFullAction(readiness) {
		capped := false
		if action == "push_hard" {
			action = "moderate"
			capped = true
		}
		if oracleReadinessIsLowConfidence(readiness) {
			confidence = health.ReadinessConfidenceLow
		} else if confidence == health.ReadinessConfidenceFinal {
			confidence = health.ReadinessConfidenceProvisional
		}
		if capped && !reasonLocked {
			reason = ls["dashboard_guidance_reason_readiness_pending"]
			if key, ok := oracleReadinessRuleCap(readiness); ok {
				reason = strings.ReplaceAll(ls["dashboard_guidance_reason_readiness_capped"], "{cap}", ls["dashboard_guidance_cap_"+key])
			}
			reasonLocked = true
		}
	}

	if sleep == nil || sleep.Confidence != health.SleepQualityConfidenceFinal {
		capped := false
		if action == "push_hard" {
			action = "moderate"
			capped = true
		}
		sleepReason := ""
		switch {
		case sleep == nil || sleep.Confidence == health.SleepQualityConfidenceMissing:
			// No night recorded at all: say so plainly, with what to do.
			confidence = health.ReadinessConfidenceLow
			sleepReason = ls["dashboard_guidance_reason_sleep_missing"]
		case sleep.Confidence == health.SleepQualityConfidenceLow:
			confidence = health.ReadinessConfidenceLow
			sleepReason = ls["dashboard_guidance_reason_sleep_low"]
		case confidence == health.ReadinessConfidenceFinal:
			confidence = health.ReadinessConfidenceProvisional
			sleepReason = ls["dashboard_guidance_reason_sleep_partial"]
		}
		if capped && !reasonLocked && sleepReason != "" {
			reason = sleepReason
		}
	}

	return oraclePresentGuidance(action, confidence, reason, ls)
}

func oraclePresentGuidance(action, confidence, reason string, ls health.LangStrings) *health.DashboardTodayGuidance {
	label := health.BuildVerdictLabel(action, ls)
	summary := ls["dashboard_guidance_summary_"+action]
	if label == "" {
		label = action
	}
	if summary == "" {
		summary = label
	}
	if reason == "" {
		reason = summary
	}
	return &health.DashboardTodayGuidance{
		Action:     action,
		Label:      label,
		Summary:    summary,
		Reason:     reason,
		Confidence: confidence,
	}
}

func oracleConservativeAction(current, cap string) string {
	if oracleVerdictRank(current) > oracleVerdictRank(cap) {
		return cap
	}
	return current
}

func oracleReadinessSupportsFullAction(readiness *health.ReadinessServingState) bool {
	return readiness != nil &&
		readiness.Status == health.ReadinessServingFresh &&
		readiness.Confidence == health.ReadinessConfidenceFinal
}

func oracleReadinessIsLowConfidence(readiness *health.ReadinessServingState) bool {
	if readiness == nil {
		return true
	}
	return readiness.Confidence == health.ReadinessConfidenceLow ||
		readiness.Status == health.ReadinessServingMissing ||
		readiness.Status == health.ReadinessServingStale ||
		readiness.Status == health.ReadinessServingLowCoverage
}

func oracleVerdictRank(v string) int {
	switch v {
	case "rest":
		return 0
	case "active_recovery":
		return 1
	case "moderate":
		return 2
	case "push_hard":
		return 3
	default:
		return 2
	}
}
