package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

type recoverySleepDay struct {
	ClassOnly  bool     `json:"class_only"`
	Day        string   `json:"day"`
	Total      *float64 `json:"total"`
	GoalHours  *float64 `json:"goal_hours"`
	Class      string   `json:"class"`
	Confidence float64  `json:"confidence"`
	Low        bool     `json:"low"`
}

func recoverySleepDays(t time.Time, byDate map[string]health.SleepRow, eff map[string]health.SleepEfficiencyResult, captures map[string]health.SleepCaptureConfidenceResult, goal *float64) []recoverySleepDay {
	days := make([]recoverySleepDay, 0, 7)
	for i := range 7 {
		day := t.AddDate(0, 0, -i).Format(isoDate)
		capture := sleepCaptureForDate(captures, day)
		// The weekly debt uses every night with a known duration, coarse or
		// without stages included; the SQL decides which durations are plausible.
		assessment := recoverySleepDay{ClassOnly: true, Day: day, Class: capture.Class, Confidence: capture.Confidence, Low: capture.LowConfidence,
			Total: byDate[day].Total, GoalHours: goal}
		days = append(days, assessment)
	}
	return days
}

var recoverySleepFeaturesSQL = `with selected as (
    select ''::text as case_id, $1::text::date as as_of_date, nullif($2::text,'')::date as epoch_start, $3::jsonb as days
), result as (` + dbtmetrics.ChipRecoverySleepSQL("selected") + `)
select debt_hours, mean_confidence, low_days, class_counts from result`

func (s *DB) recoveryFeatureContext(ctx context.Context, t time.Time, epochStart string, byDate map[string]health.SleepRow, eff map[string]health.SleepEfficiencyResult, captures map[string]health.SleepCaptureConfidenceResult, arch SleepArchitectureFeatureFields) (recoveryFeatures, error) {
	capture := sleepCaptureForDate(captures, t.Format(isoDate))
	out := recoveryFeatures{SleepArchitectureFeatureFields: arch, SleepCaptureClass: capture.Class, SleepCaptureConfidence: ptrFloat(capture.Confidence), SleepCaptureReason: capture.Reason, SleepCaptureLow: capture.LowConfidence}
	goal, err := s.chipSleepGoalHours(ctx, t.Format(isoDate))
	if err != nil {
		return out, err
	}
	payload, err := json.Marshal(recoverySleepDays(t, byDate, eff, captures, goal))
	if err != nil {
		return out, err
	}
	err = s.pool.QueryRow(ctx, recoverySleepFeaturesSQL, t.Format(isoDate), epochStart, json.RawMessage(payload)).Scan(&out.SleepDebt7dHours, &out.SleepCaptureMeanConfidence7d, &out.SleepCaptureLowDays7d, &out.SleepCaptureClassCounts7d)
	if err != nil {
		return out, fmt.Errorf("recovery sleep features %s: %w", t.Format(isoDate), err)
	}
	return out, nil
}

// chipSleepGoalHours is the manual sleep goal effective on date, or nil when
// the user has none (the SQL then applies the 7 h default).
func (s *DB) chipSleepGoalHours(ctx context.Context, date string) (*float64, error) {
	goal, err := s.GetEffectiveSleepGoal(ctx, date)
	if err != nil || goal == nil {
		return nil, err
	}
	return &goal.Hours, nil
}
