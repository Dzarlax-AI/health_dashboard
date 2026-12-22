package health

import "math"

const (
	IllnessConfidenceNone     = "none"
	IllnessConfidenceLow      = "low"
	IllnessConfidenceModerate = "moderate"
	IllnessConfidenceHigh     = "high"

	IllnessPatternRespiratory       = "respiratory"
	IllnessPatternOxygen            = "oxygen"
	IllnessPatternAutonomicProdrome = "autonomic_prodrome"
	IllnessPatternMixed             = "mixed"
)

// Sustained HR load is NOT a z-score. It is the daily sum of (hour z minus
// threshold) over awake hours above the energy z-threshold (z-hours); since stress
// formula 4 that sum is divided by the scored hours and scaled to a 15-hour day. It
// has its own scale and its own illness thresholds, independent of the
// physiological z-thresholds used for RHR/HRV/respiration/temperature. The
// numbers were validated against the default energy z-threshold (see
// docs/ai-plans/2026-06-03-illness-autonomic-prodrome.html); evidence must be
// built at IllnessLoadReferenceZThreshold regardless of the tenant's
// energy.z_threshold setting. The mild/strong thresholds are applied by the
// dbt macros illness_metric_signals_v1 and illness_hr_load_v1; the constants
// here document them for the reference tests. Since science audit stage 5 the live
// path (illness_hr_load_v2) uses personal thresholds max(p90, 1.5) and max(p95, 2.0)
// of the person's recent measured loads, so these values are floors.
const (
	IllnessLoadMild                = 1.5
	IllnessLoadStrong              = 2.0
	IllnessLoadReferenceZThreshold = 0.5
)

// PresentIllnessSuspicion preserves the evidence and explanation for the dated decision.
func PresentIllnessSuspicion(in IllnessEvidenceInput, signals []IllnessEvidenceSignal, confidence, pattern string) *IllnessSuspicion {
	return &IllnessSuspicion{
		Date:         in.Date,
		Confidence:   confidence,
		Pattern:      pattern,
		Reason:       illnessReason(confidence, pattern),
		Experimental: true,
		Signals:      signals,
		StressFlags:  append([]string(nil), in.StressFlags...),
	}
}

// ApplyIllnessSafetyCap leaves the numeric readiness/bank values intact but
// caps the prescriptive EnergyBank action when illness evidence says a hard
// recommendation would be unsafe.
func ApplyIllnessSafetyCap(resp *BriefingResponse, ls LangStrings) {
	if resp == nil || resp.IllnessSuspicion == nil {
		return
	}
	resp.IllnessSuspicion.Reason = localizedIllnessReason(ls, resp.IllnessSuspicion.Confidence, resp.IllnessSuspicion.Pattern)
	switch resp.IllnessSuspicion.Confidence {
	case IllnessConfidenceHigh:
		applyReadinessResponseCap(resp, readinessLowCap, ReadinessConfidenceLow, "illness_suspicion_high", ls)
		if resp.EnergyBank != nil && resp.EnergyBank.ActionVerdict != InsufficientData && verdictRank(resp.EnergyBank.ActionVerdict) > verdictRank("rest") {
			resp.EnergyBank.ActionVerdict = "rest"
			resp.EnergyBank.VerdictReason = ls["energy_reason_illness_suspicion_high"]
		}
	case IllnessConfidenceModerate:
		applyReadinessResponseCap(resp, readinessFairCap, ReadinessConfidenceProvisional, "illness_suspicion_moderate", ls)
		if resp.EnergyBank != nil && resp.EnergyBank.ActionVerdict != InsufficientData && verdictRank(resp.EnergyBank.ActionVerdict) > verdictRank("active_recovery") {
			resp.EnergyBank.ActionVerdict = "active_recovery"
			if resp.IllnessSuspicion.Pattern == IllnessPatternAutonomicProdrome {
				resp.EnergyBank.VerdictReason = ls["energy_reason_autonomic_prodrome_moderate"]
			} else {
				resp.EnergyBank.VerdictReason = ls["energy_reason_illness_suspicion_moderate"]
			}
		}
	}
}

func verdictRank(v string) int {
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

// localizedIllnessReason is illnessReason in the reader's language; the
// English illnessReason stays the language-neutral stored explanation.
func localizedIllnessReason(ls LangStrings, confidence, pattern string) string {
	key := "illness_reason_none"
	if pattern == IllnessPatternAutonomicProdrome && (confidence == IllnessConfidenceModerate || confidence == IllnessConfidenceLow) {
		key = "illness_reason_autonomic_" + confidence
	} else if confidence == IllnessConfidenceHigh || confidence == IllnessConfidenceModerate || confidence == IllnessConfidenceLow {
		key = "illness_reason_" + confidence
	}
	if text := ls[key]; text != "" {
		return text
	}
	return illnessReason(confidence, pattern)
}

func illnessReason(confidence, pattern string) string {
	if pattern == IllnessPatternAutonomicProdrome {
		switch confidence {
		case IllnessConfidenceModerate:
			return "Repeated autonomic strain is present during normal activity. This can happen before illness or during recovery, but it is not a diagnosis."
		case IllnessConfidenceLow:
			return "One autonomic strain signal is outside its usual range. This is not a diagnosis."
		}
	}
	switch confidence {
	case IllnessConfidenceHigh:
		return "Multiple wearable signals are consistent with respiratory stress or illness. This is not a diagnosis."
	case IllnessConfidenceModerate:
		return "Some wearable signals are consistent with respiratory stress or illness. This is not a diagnosis."
	case IllnessConfidenceLow:
		return "One mild wearable signal is outside its usual range. This is not a diagnosis."
	default:
		return "No converging wearable evidence of acute respiratory stress or illness."
	}
}

// IllnessMetricDoc is one MetricEvidenceInput as the signal macros read it.
type IllnessMetricDoc struct {
	Metric          string   `json:"metric"`
	Value           *float64 `json:"value"`
	Baseline        *float64 `json:"baseline"`
	ZScore          *float64 `json:"z_score"`
	Unit            string   `json:"unit"`
	Method          string   `json:"method"`
	Status          string   `json:"status"`
	ActivityContext string   `json:"activity_context"`
	// Personal load thresholds (sustained_hr_load only, illness_hr_load_v2); absent: the fixed 1.5 / 2.0.
	MildThreshold   *float64 `json:"mild_threshold,omitempty"`
	StrongThreshold *float64 `json:"strong_threshold,omitempty"`
}

type IllnessClusterDoc struct {
	Status  string               `json:"status"`
	Below94 int                  `json:"below94"`
	Below92 int                  `json:"below92"`
	Min     *float64             `json:"min"`
	Sources []SpO2SourceEvidence `json:"sources"`
	// Level judges the low readings against the person's usual share (oxygen_low_level_v1):
	// strong, mild or empty. Absent: the fixed counts.
	Level *string `json:"level,omitempty"`
}

// IllnessSignalsDoc is the evidence the signal macros evaluate: the dated
// metric readings, the SpO2 cluster, the fresh stress flags, the check-in
// answer and the persistence day counts.
type IllnessSignalsDoc struct {
	Resp          *IllnessMetricDoc  `json:"resp,omitempty"`
	SpO2          *IllnessMetricDoc  `json:"spo2,omitempty"`
	RHR           *IllnessMetricDoc  `json:"rhr,omitempty"`
	HRV           *IllnessMetricDoc  `json:"hrv,omitempty"`
	Temp          *IllnessMetricDoc  `json:"temp,omitempty"`
	Sleep         *IllnessMetricDoc  `json:"sleep,omitempty"`
	Load          *IllnessMetricDoc  `json:"load,omitempty"`
	Cluster       *IllnessClusterDoc `json:"cluster,omitempty"`
	Flags         []string           `json:"flags"`
	Checkin       string             `json:"checkin"`
	ObjectiveDays int                `json:"objective_days"`
	AutonomicDays int                `json:"autonomic_days"`
}

// illnessFinite maps a non-finite measurement to absent (null): it never
// compares as a signal, exactly as NaN did.
func illnessFinite(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func metricDocOf(in *MetricEvidenceInput) *IllnessMetricDoc {
	if in == nil {
		return nil
	}
	return &IllnessMetricDoc{Metric: in.Metric, Value: illnessFinite(in.Value), Baseline: illnessFinite(in.Baseline),
		ZScore: illnessFinite(in.ZScore), Unit: in.Unit, Method: in.Method, Status: in.Status, ActivityContext: in.ActivityContext,
		MildThreshold: in.LoadMildThreshold, StrongThreshold: in.LoadStrongThreshold}
}

func (in IllnessEvidenceInput) SignalsDoc() IllnessSignalsDoc {
	doc := IllnessSignalsDoc{Resp: metricDocOf(in.RespiratoryRate), SpO2: metricDocOf(in.SpO2Average),
		RHR: metricDocOf(in.RHR), HRV: metricDocOf(in.HRV), Temp: metricDocOf(in.WristTempDeviation),
		Sleep: metricDocOf(in.SleepDisruption), Load: metricDocOf(in.SustainedHRLoad), Flags: in.StressFlags,
		ObjectiveDays: in.ObjectivePatternDays, AutonomicDays: in.AutonomicPatternDays}
	if c := in.SpO2LowCluster; c != nil {
		doc.Cluster = &IllnessClusterDoc{Status: c.Status, Below94: c.Below94Count, Below92: c.Below92Count,
			Min: illnessFinite(c.Min), Sources: c.Sources, Level: in.SpO2LowLevel}
	}
	if in.SubjectiveCheckin != nil {
		doc.Checkin = in.SubjectiveCheckin.Answer
	}
	return doc
}
