package health

import (
	"fmt"
	"math"
	"time"
)

// SleepDurationBalanceWindowDays is deliberately a transparent accounting
// window. It is not a physiological debt or a recommendation for the next
// night.
const SleepDurationBalanceWindowDays = 14

const (
	// SleepBalanceMinMeasuredPeriods is the least number of fully covered
	// periods that yields a balance (plan §5a p.3). Periods without complete
	// coverage contribute nothing: never a deficit and never a fill.
	SleepBalanceMinMeasuredPeriods = 6
	// SleepBalanceDefaultGoalHours applies when the user has no manual goal
	// (plan D-3); it is the AASM/SRS adult minimum, not a personal need.
	SleepBalanceDefaultGoalHours = 7.0

	SleepGoalSourceManual  = "manual"
	SleepGoalSourceDefault = "default"
	SleepGoalSourceMixed   = "mixed"
)

const (
	SleepBalanceCoverageComplete = "complete"
	SleepBalanceCoveragePartial  = "partial"
	SleepBalanceCoverageUnknown  = "unknown"

	SleepBalanceStateComplete   = "complete"
	SleepBalanceStatePartial    = "partial"
	SleepBalanceStateIncomplete = "incomplete"

	SleepBalanceConfidenceNormal = "normal"
	SleepBalanceConfidenceLow    = "low"
)

// SleepGoal is a manual, versioned user target. It intentionally does not
// claim to be a biological sleep need. A new effective date supersedes the
// prior target only for later balance periods.
type SleepGoal struct {
	EffectiveDate string
	Hours         float64
	Version       string
}

// ValidateSleepGoal keeps the request boundary and durable storage aligned on
// the small, user-facing manual-goal contract. It does not assign medical
// meaning to the target; it only validates a dated preference.
func ValidateSleepGoal(goal SleepGoal) error {
	if goal.Version == "" || math.IsNaN(goal.Hours) || goal.Hours < 5 || goal.Hours > 11 {
		return fmt.Errorf("invalid manual sleep goal")
	}
	if _, err := time.Parse("2006-01-02", goal.EffectiveDate); err != nil {
		return fmt.Errorf("invalid sleep goal effective date %q", goal.EffectiveDate)
	}
	return nil
}

// CompletedSleepEpisode is a source-selected, deduplicated episode emitted by
// the controlled adapter. The balance calculator rejects overlapping episodes
// rather than silently double counting them.
type CompletedSleepEpisode struct {
	ID                 string
	Start              time.Time
	End                time.Time
	Source             string
	SourceEpoch        string
	InputHash          string
	CoverageGeneration string
	CaptureState       string
	DurationAssessment string
}

// SleepBalanceCoverage closes one tenant-local [D-1 noon, D noon) period.
// Complete coverage can validly contain no episodes; missing or partial
// coverage must remain incomplete and must never be filled from an average.
type SleepBalanceCoverage struct {
	WakeDate           string
	CaptureState       string
	CoverageGeneration string
}

type SleepDurationBalancePeriod struct {
	WakeDate           string
	Start              time.Time
	End                time.Time
	GoalHours          float64
	GoalSource         string
	TotalSleepHours    float64
	DeltaHours         float64
	CaptureState       string
	DurationAssessment string
}

// SleepDurationBalance is an explainable arithmetic result over the periods
// with an explicit complete coverage commitment. BalanceHours is nil unless at
// least SleepBalanceMinMeasuredPeriods of the fourteen periods are measured;
// the goal is the manual goal in effect, else SleepBalanceDefaultGoalHours.
type SleepDurationBalance struct {
	WakeDate          string
	WindowStartDate   string
	CalculatedThrough time.Time
	State             string
	Confidence        string
	IncompleteReason  string
	LastCompleteDate  string
	BalanceHours      *float64
	GoalSource        string
	MeasuredPeriods   int
	RequiredPeriods   int
	Periods           []SleepDurationBalancePeriod
}
