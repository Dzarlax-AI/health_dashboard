package health

// ResolveDashboardTodayGuidance turns the final EnergyBank verdict and its
// confidence context into one conservative dashboard action. It never
// promotes an existing verdict.
func ResolveDashboardTodayGuidance(
	energy *EnergyBank,
	readiness *ReadinessServingState,
	illness *IllnessSuspicion,
	sleep *SleepQualityBreakdown,
	ls LangStrings,
) *DashboardTodayGuidance {
	if energy == nil || energy.ActionVerdict == "" {
		return nil
	}
	if ls == nil {
		ls = GetStrings("en")
	}

	action := energy.ActionVerdict
	confidence := ReadinessConfidenceFinal
	reason := energy.VerdictReason
	reasonLocked := false

	if illness != nil {
		switch illness.Confidence {
		case IllnessConfidenceHigh:
			action = conservativeAction(action, "rest")
			confidence = ReadinessConfidenceLow
			reasonLocked = true
		case IllnessConfidenceModerate:
			action = conservativeAction(action, "active_recovery")
			confidence = ReadinessConfidenceProvisional
			reasonLocked = true
		}
	}

	// Data-completeness states (readiness still arriving, sleep not final)
	// may cap the action, but they replace the reader-facing reason only when
	// they actually changed it. Otherwise the substantive EnergyBank reason
	// stays the main line: bookkeeping is never the day's headline.
	if !readinessSupportsFullAction(readiness) {
		capped := false
		if action == "push_hard" {
			action = "moderate"
			capped = true
		}
		if readinessIsLowConfidence(readiness) {
			confidence = ReadinessConfidenceLow
		} else if confidence == ReadinessConfidenceFinal {
			confidence = ReadinessConfidenceProvisional
		}
		if capped && !reasonLocked {
			reason = ls["dashboard_guidance_reason_readiness_pending"]
			reasonLocked = true
		}
	}

	if sleep == nil || sleep.Confidence != SleepQualityConfidenceFinal {
		capped := false
		if action == "push_hard" {
			action = "moderate"
			capped = true
		}
		sleepReason := ""
		switch {
		case sleep == nil || sleep.Confidence == SleepQualityConfidenceMissing:
			// No night recorded at all: say so plainly, with what to do.
			confidence = ReadinessConfidenceLow
			sleepReason = ls["dashboard_guidance_reason_sleep_missing"]
		case sleep.Confidence == SleepQualityConfidenceLow:
			confidence = ReadinessConfidenceLow
			sleepReason = ls["dashboard_guidance_reason_sleep_low"]
		case confidence == ReadinessConfidenceFinal:
			confidence = ReadinessConfidenceProvisional
			sleepReason = ls["dashboard_guidance_reason_sleep_partial"]
		}
		if capped && !reasonLocked && sleepReason != "" {
			reason = sleepReason
		}
	}

	return presentDashboardTodayGuidance(action, confidence, reason, ls)
}

// Reason codes returned by the today_guidance_v1 dbt macro.
const (
	GuidanceReasonEnergy           = "energy"
	GuidanceReasonReadinessPending = "readiness_pending"
	GuidanceReasonSleepMissing     = "sleep_missing"
	GuidanceReasonSleepLow         = "sleep_low"
	GuidanceReasonSleepPartial     = "sleep_partial"
)

// PresentDashboardTodayGuidance localises the decision computed by the
// today_guidance_v1 macro. energyReason is EnergyBank's own reason, used when
// no data-completeness state replaced it.
func PresentDashboardTodayGuidance(action, confidence, reasonCode, energyReason string, ls LangStrings) *DashboardTodayGuidance {
	if ls == nil {
		ls = GetStrings("en")
	}
	reason := energyReason
	if reasonCode != GuidanceReasonEnergy {
		reason = ls["dashboard_guidance_reason_"+reasonCode]
	}
	return presentDashboardTodayGuidance(action, confidence, reason, ls)
}

func presentDashboardTodayGuidance(action, confidence, reason string, ls LangStrings) *DashboardTodayGuidance {
	label := BuildVerdictLabel(action, ls)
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
	return &DashboardTodayGuidance{
		Action:     action,
		Label:      label,
		Summary:    summary,
		Reason:     reason,
		Confidence: confidence,
	}
}

func conservativeAction(current, cap string) string {
	if verdictRank(current) > verdictRank(cap) {
		return cap
	}
	return current
}

func readinessSupportsFullAction(readiness *ReadinessServingState) bool {
	return readiness != nil &&
		readiness.Status == ReadinessServingFresh &&
		readiness.Confidence == ReadinessConfidenceFinal
}

func readinessIsLowConfidence(readiness *ReadinessServingState) bool {
	if readiness == nil {
		return true
	}
	return readiness.Confidence == ReadinessConfidenceLow ||
		readiness.Status == ReadinessServingMissing ||
		readiness.Status == ReadinessServingStale ||
		readiness.Status == ReadinessServingLowCoverage
}
