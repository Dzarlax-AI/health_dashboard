package health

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
