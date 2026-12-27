// Package dayfacts is what a text about the day may use: facts the server has
// measured, compared and ranked. Pure: no database, no clock, no AI.
package dayfacts

// Material is the day as it stood at Date, Hour:Minute.
type Material struct {
	Date         string
	Hour, Minute int
	NightPartial bool
	// Daytime: the person has been up for hours, so the last night is no news any
	// more. It is told only where it explains the advice or little energy.
	Daytime bool
	// Facts are ordered, the most important first.
	Facts    []Fact
	Workouts []Workout
	// SportSteps are the steps of the hours in which a sport other than walking
	// took place: at most so many of the day's steps belong to it.
	SportSteps float64
	Answers    []Answer
	Decision   Decision
	Story      Story
	// Stress is set when Today marks the daytime stress as above the usual.
	Stress *Stress
	// Hindsight: the stored decision knows an answer given after this moment, so
	// a replay of the moment would not be honest.
	Hindsight bool
}

// Fact is one metric against the personal norm (day_facts_v1). DaysHighest and
// DaysLowest say "the highest (lowest) in N days", today included.
type Fact struct {
	Metric         string // sleep, recovery, night_hr, night_hrv, steps, load, energy
	Value, Usual   float64
	NormDays       int
	Worse          bool
	DaysHighest    *int
	DaysLowest     *int
	Week           *float64
	WeekBefore     *float64
	Held           string // why it counts for less: night_partial, day_goes_on, single_sign
	Importance     float64
	Notable        bool
	WeekImportance float64
}

// Stress is when the pulse at rest stood above the personal one today.
type Stress struct {
	Hour    int  // when it stood highest
	Strong  bool // far above
	Settled bool // two hours at rest in a row were usual since
	Still   bool // above the usual in the newest hour at rest, a recent one
}

// Workout is a finished workout of the day. Usual values are the mean of the
// last workouts of the same type.
type Workout struct {
	Name                  string
	Minutes               float64
	HR, KM                *float64
	Peak, KCal            *float64 // for the note of the workout
	UsualMinutes, UsualHR *float64
}

// Answer is how the person said they felt.
type Answer struct {
	DaysAgo int
	Answer  string // great, ok, meh, sick
	Later   bool
}

// Decision is what the server has decided for the hour. A text may not weaken it.
type Decision struct {
	Kind, Part   string
	Reasons      []string
	Restrictions []string
}
