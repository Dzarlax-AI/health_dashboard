package health

import "strings"

// Reason codes returned by the today_guidance_v1 dbt macro.
const (
	GuidanceReasonEnergy           = "energy"
	GuidanceReasonReadinessPending = "readiness_pending"
	// GuidanceReasonReadinessCapped means a rule (not missing data) holds the
	// readiness score back; the macro's cap_key names the rule.
	GuidanceReasonReadinessCapped = "readiness_capped"
	GuidanceReasonSleepMissing    = "sleep_missing"
	GuidanceReasonSleepLow        = "sleep_low"
	GuidanceReasonSleepPartial    = "sleep_partial"
)

// PresentDashboardTodayGuidance localises the decision computed by the
// today_guidance_v1 macro. energyReason is EnergyBank's own reason, used when
// no data-completeness state replaced it. capKey names the readiness cap rule
// for GuidanceReasonReadinessCapped and is ignored for other reason codes.
func PresentDashboardTodayGuidance(action, confidence, reasonCode, capKey, energyReason string, ls LangStrings) *DashboardTodayGuidance {
	if ls == nil {
		ls = GetStrings("en")
	}
	reason := energyReason
	if reasonCode != GuidanceReasonEnergy {
		reason = ls["dashboard_guidance_reason_"+reasonCode]
		if reasonCode == GuidanceReasonReadinessCapped {
			label := ls["dashboard_guidance_cap_"+capKey]
			if label == "" {
				label = ls["dashboard_guidance_cap_generic"]
			}
			reason = strings.ReplaceAll(reason, "{cap}", label)
		}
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

// DisplayEnergyBank preserves the measured reserve and the original decision
// inputs. Present the final dashboard cap only for an actionable bank.
func (b *BriefingResponse) DisplayEnergyBank() *EnergyBank {
	if b == nil || b.EnergyBankStatus == "stale" {
		return nil
	}
	bank, g := b.EnergyBank, b.TodayGuidance
	if bank == nil || bank.ActionVerdict == InsufficientData || g == nil || g.Action == "" {
		return bank
	}
	display := *bank
	display.ActionVerdict, display.VerdictLabel, display.VerdictReason = g.Action, g.Label, g.Reason
	display.VerdictSeverity = VerdictSeverity(g.Action)
	return &display
}
