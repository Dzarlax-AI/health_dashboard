package insight

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Result is the published insight_day result (versions 1 to 4 decode alike) (design section 5). Numbers are
// numbers; texts are chosen from keys at presentation time.
type Result struct {
	Schema    string          `json:"schema"`
	Version   int             `json:"-"` // formula version named by Schema, set by ParseResult
	PolicyRev string          `json:"policy_rev"`
	Verdict   ResultVerdict   `json:"verdict"`
	Monitor   []ResultTile    `json:"monitor"`
	Findings  []ResultFinding `json:"findings"`
	Lines     []ResultLine    `json:"lines"`
	Omitted   []ResultOmitted `json:"omitted"`
	Domains   []ResultDomain  `json:"domains"`
	AllUsual  bool            `json:"all_usual"`
	Evening   *ResultEvening  `json:"evening"`
	// SleepNeed and TypicalWakeMin are calculated by dbt in /2 results; /1
	// results lack them.
	SleepNeed      *ResultSleepNeed `json:"sleep_need"`
	TypicalWakeMin *int             `json:"typical_wake_min"`
	// Presentation is the verdict rules block of /3 results; earlier results
	// lack it.
	Presentation *Presentation `json:"presentation"`
}

// ResultSleepNeed is the sleep need of a /2 result. Hours is null with basis
// "none" (neither a goal nor seven comparable nights).
type ResultSleepNeed struct {
	Hours  *float64 `json:"hours"`
	Basis  string   `json:"basis"`
	N      int      `json:"n"`
	Window struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"window"`
}

type ResultVerdict struct {
	State           string            `json:"state"`
	Mode            string            `json:"mode"`
	TitleKeys       map[string]string `json:"title_keys"`
	ReasonFindingID string            `json:"reason_finding_id"`
	ReasonKey       string            `json:"reason_key"`
	ActionID        string            `json:"action_id"`
	ReadinessEcho   *float64          `json:"readiness_echo"`
}

type ResultTile struct {
	Key            string   `json:"key"`
	Value          *float64 `json:"value"`
	Unit           string   `json:"unit"`
	UsualLow       *float64 `json:"usual_low"`
	UsualHigh      *float64 `json:"usual_high"`
	State          string   `json:"state"`
	StateReason    string   `json:"state_reason"`
	AsOf           string   `json:"as_of"`
	ExplanationKey string   `json:"explanation_key"`
}

type ResultFinding struct {
	FindingKey     string         `json:"finding_key"`
	Kind           string         `json:"kind"`
	Direction      string         `json:"direction"`
	Metrics        []string       `json:"metrics"`
	Novelty        string         `json:"novelty"`
	Rank           int            `json:"rank"`
	Action         string         `json:"action"`
	Safety         bool           `json:"safety"`
	TextKey        string         `json:"text_key"`
	Values         map[string]any `json:"values"`
	Norm           map[string]any `json:"norm"`
	ExplanationKey string         `json:"explanation_key"`
}

type ResultLine struct {
	FindingKey string   `json:"finding_key"`
	Kind       string   `json:"kind"`
	Direction  string   `json:"direction"`
	Metrics    []string `json:"metrics"`
	Novelty    string   `json:"novelty"`
	Streak     int      `json:"streak"`
}

type ResultOmitted struct {
	FindingKey string `json:"finding_key"`
	Kind       string `json:"kind"`
	Direction  string `json:"direction"`
}

type ResultDomain struct {
	Key        string `json:"key"`
	State      string `json:"state"`
	FindingKey string `json:"finding_key"`
}

type ResultEvening struct {
	WakeMin    int     `json:"wake_min"`
	BedtimeMin int     `json:"bedtime_min"`
	SleepNeedH float64 `json:"sleep_need_h"`
	Basis      string  `json:"basis"`
}

// WriteFormulaVersion is the insight_day formula version the backend writes
// (/4: the /3 result, except that the receipt day's own resting heart rate and
// HRV are partial: tile state "partial", and the findings read the last
// complete day).
// /5: the /4 result, except that the resting heart rate and HRV series are the
// night values of the wake dates (science audit stage 4): the receipt day's
// value is the night of the day, a preliminary one (tile state "partial",
// state_reason "provisional_night") before the noon commitment, and a night
// that is not there leaves the latest night value with its date.
//
// /6: the /5 result, except that the "implausible" rule (max_jump) no longer applies to the night
// keys resting_hr and hrv: a night value is a median over a whole night, and a genuine first-night
// rise is the signal to show. Other keys keep max_jump.
//
// /7: the /6 result, except that the monitor judges resting_hr and hrv against the readiness night
// baseline of the tile day (inputs.night_baselines, health.BuildNightBaseline), HRV on the ln scale.
//
// /8: the /7 result, except that a night baseline with fewer than 3 nights dated D-20..D-7 is "stale"
// (science audit stage 5, freshness): the tile keeps its value and date, state "insufficient" with
// state_reason "stale", no verdict. The baseline also skips a value <= 0 and counts one night per date.
// Readiness formula 7 applies the same freshness rule.
const WriteFormulaVersion = 8

// ReadableFormulaVersions are the insight_day formula versions the readers and
// the decoder accept side by side (the backend writes only WriteFormulaVersion;
// /1 and /2 stay readable for delivered revisions and for a rollback).
var ReadableFormulaVersions = []int{1, 2, 3, 4, 5, 6, 7, 8}

// SchemaFor is the result schema string of a formula version.
func SchemaFor(version int) string { return fmt.Sprintf("insight_day/%d", version) }

// FormulaVersionOfSchema returns the formula version named by a result schema
// string, or false when it is not a readable insight_day schema.
func FormulaVersionOfSchema(schema string) (int, bool) {
	for _, v := range ReadableFormulaVersions {
		if schema == SchemaFor(v) {
			return v, true
		}
	}
	return 0, false
}

// ParseResult decodes a published result of any readable formula version and
// rejects another schema. Version tells which one it was.
func ParseResult(raw []byte) (*Result, error) {
	var r Result
	if err := json.Unmarshal(raw, &r); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) && strings.HasPrefix(typeErr.Field, "presentation") {
			// a block of the wrong shape is unpublished, like an incomplete one
			return nil, fmt.Errorf("%w: %v", ErrIncompletePresentation, err)
		}
		return nil, err
	}
	version, ok := FormulaVersionOfSchema(r.Schema)
	if !ok {
		return nil, errors.New("not a readable insight_day result")
	}
	r.Version = version
	if version >= 3 {
		if err := validatePresentation(raw); err != nil {
			return nil, err
		}
	}
	return &r, nil
}

// Float returns a numeric value of a findings map.
func Float(m map[string]any, key string) (float64, bool) {
	v, ok := m[key].(float64)
	return v, ok
}
