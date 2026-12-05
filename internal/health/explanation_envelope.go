package health

import (
	"fmt"
	"time"
)

const (
	ExplanationKindReadiness     = "readiness"
	ExplanationKindSleepDuration = "sleep_duration"
)

// ExplanationEnvelope is the internal shared header for typed explanation
// variants. It is not part of the HTTP API in unit 0.4. Exactly one variant is
// non-nil and it must match Kind.
type ExplanationEnvelope struct {
	Kind        string // "readiness" | "sleep_duration"
	Date        string
	RuleVersion string // readiness: "readiness_score:3"; sleep: SleepComparisonRuleVersion
	Inputs      []ExplanationInput
	Baselines   []ExplanationBaseline
	Limitations []ExplanationLimitation

	Readiness     *ReadinessExplanation
	SleepDuration *SleepDurationExplanation
}

// SleepDurationExplanation carries every SleepDurationComparison field except
// the two the envelope header owns (wake date and rule version), with the same
// types so nothing is lost (nil DeltaMinutes stays distinct from 0).
type SleepDurationExplanation struct {
	Status                string     `json:"status"`
	DurationMinutes       *int       `json:"duration_minutes"`
	ReferenceMinutes      *int       `json:"reference_minutes"`
	EligibleNights        *int       `json:"eligible_nights"`
	DeltaMinutes          *int       `json:"delta_minutes"`
	WindowStart           string     `json:"window_start"`
	WindowEndExclusive    string     `json:"window_end_exclusive"`
	Source                string     `json:"source,omitempty"`
	PreferredSleepSource  string     `json:"preferred_sleep_source,omitempty"`
	SourceSelectionReason string     `json:"source_selection_reason,omitempty"`
	Capture               string     `json:"capture,omitempty"`
	Assessment            string     `json:"assessment,omitempty"`
	Finalization          string     `json:"finalization,omitempty"`
	ObservedAt            *time.Time `json:"observed_at,omitempty"`
	FactVersion           string     `json:"fact_version,omitempty"`
}

// Envelope wraps the comparison. The common header is derived from it.
func (c SleepDurationComparison) Envelope() ExplanationEnvelope {
	inputs := []ExplanationInput{{Key: "duration_minutes", Unit: "min", Window: "wake_date", Source: c.Source}}
	if c.DurationMinutes != nil {
		v := float64(*c.DurationMinutes)
		inputs[0].Value = &v
		inputs[0].N = 1
	}
	baseline := ExplanationBaseline{Key: "duration", N: 0, Window: c.WindowStart + "/" + c.WindowEndExclusive, State: "insufficient_observations"}
	if c.ReferenceMinutes != nil {
		v := float64(*c.ReferenceMinutes)
		baseline.Center = &v
	}
	if c.EligibleNights != nil {
		baseline.N = *c.EligibleNights
	}
	if c.Status == SleepComparisonAvailable {
		baseline.State = "valid"
	}
	var limitations []ExplanationLimitation
	if c.Status != SleepComparisonAvailable {
		limitations = []ExplanationLimitation{{Code: c.Status}}
	}
	return ExplanationEnvelope{
		Kind: ExplanationKindSleepDuration, Date: c.WakeDate, RuleVersion: c.RuleVersion,
		Inputs: inputs, Baselines: []ExplanationBaseline{baseline}, Limitations: limitations,
		SleepDuration: &SleepDurationExplanation{
			Status: c.Status, DurationMinutes: c.DurationMinutes, ReferenceMinutes: c.ReferenceMinutes,
			EligibleNights: c.EligibleNights, DeltaMinutes: c.DeltaMinutes,
			WindowStart: c.WindowStart, WindowEndExclusive: c.WindowEndExclusive,
			Source: c.Source, PreferredSleepSource: c.PreferredSleepSource,
			SourceSelectionReason: c.SourceSelectionReason, Capture: c.Capture,
			Assessment: c.Assessment, Finalization: c.Finalization,
			ObservedAt: c.ObservedAt, FactVersion: c.FactVersion,
		},
	}
}

// SleepDurationComparison restores the original comparison from the envelope.
func (e ExplanationEnvelope) SleepDurationComparison() (SleepDurationComparison, error) {
	if err := e.validateVariant(); err != nil {
		return SleepDurationComparison{}, err
	}
	if e.Kind != ExplanationKindSleepDuration {
		return SleepDurationComparison{}, fmt.Errorf("envelope kind %q is not %q", e.Kind, ExplanationKindSleepDuration)
	}
	s := e.SleepDuration
	return SleepDurationComparison{
		WakeDate: e.Date, Status: s.Status, DurationMinutes: s.DurationMinutes,
		Source: s.Source, PreferredSleepSource: s.PreferredSleepSource,
		SourceSelectionReason: s.SourceSelectionReason, Capture: s.Capture,
		Assessment: s.Assessment, Finalization: s.Finalization,
		WindowStart: s.WindowStart, WindowEndExclusive: s.WindowEndExclusive,
		EligibleNights: s.EligibleNights, ReferenceMinutes: s.ReferenceMinutes,
		DeltaMinutes: s.DeltaMinutes, RuleVersion: e.RuleVersion,
		ObservedAt: s.ObservedAt, FactVersion: s.FactVersion,
	}, nil
}

// Envelope wraps the readiness explanation with its shared header.
func (e ReadinessExplanation) Envelope() ExplanationEnvelope {
	return ExplanationEnvelope{
		Kind: ExplanationKindReadiness, Date: e.Date,
		RuleVersion: fmt.Sprintf("readiness_score:%d", e.FormulaVersion),
		Inputs:      e.Inputs, Baselines: e.Baselines, Limitations: e.Limitations,
		Readiness: &e,
	}
}

func (e ExplanationEnvelope) validateVariant() error {
	switch {
	case e.Readiness != nil && e.SleepDuration != nil:
		return fmt.Errorf("envelope has more than one variant")
	case e.Readiness == nil && e.SleepDuration == nil:
		return fmt.Errorf("envelope has no variant")
	case e.Readiness != nil && e.Kind != ExplanationKindReadiness,
		e.SleepDuration != nil && e.Kind != ExplanationKindSleepDuration:
		return fmt.Errorf("envelope kind %q does not match its variant", e.Kind)
	}
	return nil
}
