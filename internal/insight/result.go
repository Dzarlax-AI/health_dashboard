package insight

import (
	"encoding/json"
	"errors"
)

// Result is the published insight_day/1 result (design section 5). Numbers are
// numbers; texts are chosen from keys at presentation time.
type Result struct {
	Schema    string          `json:"schema"`
	PolicyRev string          `json:"policy_rev"`
	Verdict   ResultVerdict   `json:"verdict"`
	Monitor   []ResultTile    `json:"monitor"`
	Findings  []ResultFinding `json:"findings"`
	Lines     []ResultLine    `json:"lines"`
	Omitted   []ResultOmitted `json:"omitted"`
	Domains   []ResultDomain  `json:"domains"`
	AllUsual  bool            `json:"all_usual"`
	Evening   *ResultEvening  `json:"evening"`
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

// ParseResult decodes a published result and rejects another schema.
func ParseResult(raw []byte) (*Result, error) {
	var r Result
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if r.Schema != "insight_day/1" {
		return nil, errors.New("not an insight_day/1 result")
	}
	return &r, nil
}

// Float returns a numeric value of a findings map.
func Float(m map[string]any, key string) (float64, bool) {
	v, ok := m[key].(float64)
	return v, ok
}
