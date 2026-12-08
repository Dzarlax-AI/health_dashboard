package api

import (
	"time"

	"health-receiver/internal/health"
)

// SleepGoalRequest is a user-selected descriptive target. It is not a claim
// about biological need and must never be inferred from readiness or an AI
// response.
type SleepGoalRequest struct {
	EffectiveDate string  `json:"effective_date"`
	GoalHours     float64 `json:"goal_hours"`
}

type SleepGoalValue struct {
	EffectiveDate string  `json:"effective_date"`
	GoalHours     float64 `json:"goal_hours"`
	Version       string  `json:"version"`
}

type SleepGoalResponse struct {
	Goal *SleepGoalValue `json:"goal"`
}

type SleepDurationBalancePeriod struct {
	WakeDate           string    `json:"wake_date"`
	Start              time.Time `json:"start"`
	End                time.Time `json:"end"`
	GoalHours          float64   `json:"goal_hours"`
	GoalSource         string    `json:"goal_source,omitempty"`
	TotalSleepHours    float64   `json:"total_sleep_hours"`
	DeltaHours         float64   `json:"delta_hours"`
	CaptureState       string    `json:"capture_state"`
	DurationAssessment string    `json:"duration_assessment"`
}

// SleepDurationBalanceResponse is transparent accounting relative to the
// sleep goal (manual, else a 7 h default; see goal_source) over the measured
// periods only. Null balance_hours is deliberate: it means fewer than the
// required measured periods are available, never an estimate of zero.
// goal_source, measured_periods and required_periods are additive optional
// fields: "manual", "default" or "mixed"; state is "complete" (14/14),
// "partial" (6-13 measured, balance returned, confidence low) or "incomplete".
type SleepDurationBalanceResponse struct {
	WakeDate          string                       `json:"wake_date"`
	WindowStartDate   string                       `json:"window_start_date"`
	CalculatedThrough time.Time                    `json:"calculated_through"`
	State             string                       `json:"state"`
	Confidence        string                       `json:"confidence"`
	IncompleteReason  string                       `json:"incomplete_reason,omitempty"`
	LastCompleteDate  string                       `json:"last_complete_date,omitempty"`
	BalanceHours      *float64                     `json:"balance_hours"`
	GoalSource        string                       `json:"goal_source,omitempty"`
	MeasuredPeriods   *int                         `json:"measured_periods,omitempty"`
	RequiredPeriods   *int                         `json:"required_periods,omitempty"`
	Periods           []SleepDurationBalancePeriod `json:"periods"`
}

func NewSleepDurationBalanceResponse(value health.SleepDurationBalance) SleepDurationBalanceResponse {
	periods := make([]SleepDurationBalancePeriod, 0, len(value.Periods))
	for _, period := range value.Periods {
		periods = append(periods, SleepDurationBalancePeriod{
			WakeDate: period.WakeDate, Start: period.Start, End: period.End, GoalHours: period.GoalHours, GoalSource: period.GoalSource,
			TotalSleepHours: period.TotalSleepHours, DeltaHours: period.DeltaHours,
			CaptureState: period.CaptureState, DurationAssessment: period.DurationAssessment,
		})
	}
	var measured, required *int
	if value.RequiredPeriods > 0 { // snapshots saved before v2 carry no coverage counts
		measured, required = &value.MeasuredPeriods, &value.RequiredPeriods
	}
	return SleepDurationBalanceResponse{
		WakeDate: value.WakeDate, WindowStartDate: value.WindowStartDate, CalculatedThrough: value.CalculatedThrough,
		State: value.State, Confidence: value.Confidence, IncompleteReason: value.IncompleteReason,
		LastCompleteDate: value.LastCompleteDate, BalanceHours: value.BalanceHours, Periods: periods,
		GoalSource: value.GoalSource, MeasuredPeriods: measured, RequiredPeriods: required,
	}
}
