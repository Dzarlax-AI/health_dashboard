// Package insight holds the Go side of the insight_day/1 decision (insights
// v2): the receipt inputs Go collects, the dbt result Go reads, and the
// localized presentation built from catalog keys. dbt is the only calculator;
// nothing here ranks or scores findings.
package insight

import (
	"encoding/json"
	"math"
	"sort"
)

// Point is one [date, value] item of a receipt series. Values are rounded to
// three decimals so the receipt, and therefore its hash, is stable.
type Point struct {
	Date  string
	Value float64
}

func (p Point) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{p.Date, Round3(p.Value)})
}

// Round3 rounds to three decimals.
func Round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// Energy is the part of energy_bank/4 the receipt carries, in the shape the I1
// dbt models read: {eod, capacity}. eod is the day's recorded morning level;
// the drifting current level is left out so the hash does not change as the
// day's energy drains.
type Energy struct {
	EOD      *int `json:"eod"`
	Capacity int  `json:"capacity"`
}

// Shown is a finding delivered on an earlier day.
type Shown struct {
	Date       string `json:"date"`
	FindingKey string `json:"finding_key"`
	Direction  string `json:"direction,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

// Inputs is the receipt of insight_day/1 (design section 3).
type Inputs struct {
	Date              string             `json:"date"`
	PolicyRev         string             `json:"policy_rev"`
	Mode              string             `json:"mode,omitempty"`
	Readiness         *int               `json:"readiness"`
	IllnessConfidence string             `json:"illness_confidence"`
	Energy            *Energy            `json:"energy"`
	Series            map[string][]Point `json:"series"`
	NightPoints       map[string][]Point `json:"night_points"`
	SleepNights       []string           `json:"sleep_nights"`
	TypicalWakeMin    *int               `json:"typical_wake_min"`
	SleepNeedH        *float64           `json:"sleep_need_h"`
	SleepNeedBasis    string             `json:"sleep_need_basis,omitempty"`
	Shown             []Shown            `json:"shown"`
}

// Canonical sorts every list so equal facts give equal JSON, and returns the
// receipt JSON.
func (in *Inputs) Canonical() ([]byte, error) {
	for _, m := range []map[string][]Point{in.Series, in.NightPoints} {
		for _, pts := range m {
			sort.SliceStable(pts, func(i, j int) bool {
				if pts[i].Date != pts[j].Date {
					return pts[i].Date < pts[j].Date
				}
				return pts[i].Value < pts[j].Value
			})
		}
	}
	sort.Strings(in.SleepNights)
	sort.SliceStable(in.Shown, func(i, j int) bool {
		a, b := in.Shown[i], in.Shown[j]
		if a.Date != b.Date {
			return a.Date < b.Date
		}
		return a.FindingKey < b.FindingKey
	})
	if in.Series == nil {
		in.Series = map[string][]Point{}
	}
	if in.NightPoints == nil {
		in.NightPoints = map[string][]Point{}
	}
	if in.SleepNights == nil {
		in.SleepNights = []string{}
	}
	if in.Shown == nil {
		in.Shown = []Shown{}
	}
	return json.Marshal(in)
}
