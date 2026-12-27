// Package insight holds the Go side of the insight_day/1 decision (insights
// v2): the receipt inputs Go collects, the dbt result Go reads, and the
// localized presentation built from catalog keys. dbt is the only calculator;
// nothing here ranks or scores findings.
package insight

import (
	"encoding/json"
	"fmt"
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

// UnmarshalJSON reads the [date, value] pair MarshalJSON writes.
func (p *Point) UnmarshalJSON(b []byte) error {
	var pair []json.RawMessage
	if err := json.Unmarshal(b, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return fmt.Errorf("series point must be [date, value], got %d items", len(pair))
	}
	if err := json.Unmarshal(pair[0], &p.Date); err != nil {
		return err
	}
	return json.Unmarshal(pair[1], &p.Value)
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

// SleepNight is one completed night of the /2 receipt: the raw facts dbt needs
// to decide the cohort and the sleep need. Hours are unrounded.
type SleepNight struct {
	Date         string  `json:"date"`
	Hours        float64 `json:"hours"`
	Status       string  `json:"status"`
	Finalization string  `json:"finalization"`
	Source       string  `json:"source"`
	Epoch        string  `json:"epoch"`
	Algorithm    string  `json:"algorithm"`
}

// WakeTime is the local wake time of one day, in minutes after midnight.
type WakeTime struct {
	Date    string `json:"date"`
	Minutes int    `json:"minutes"`
}

// Inputs is the receipt of insight_day (design section 3). Version 1 carries
// the calculated TypicalWakeMin, SleepNeedH and SleepNeedBasis; version 2
// carries their raw inputs (SleepGoalH, SleepAnchor, SleepHistory, WakeTimes)
// and dbt calculates them.
type Inputs struct {
	Date              string             `json:"date"`
	PolicyRev         string             `json:"policy_rev"`
	Mode              string             `json:"mode,omitempty"`
	Readiness         *int               `json:"readiness"`
	IllnessConfidence string             `json:"illness_confidence"`
	Energy            *Energy            `json:"energy"`
	Series            map[string][]Point `json:"series"`
	NightPoints       map[string][]Point `json:"night_points"`
	// Provisional (insight_day/5) lists the series keys whose value of the receipt day is a night not
	// yet committed (the morning before the noon commitment): the tile shows it as preliminary and the
	// findings read the last complete night.
	Provisional []string `json:"provisional,omitempty"`
	// PulseToday (insight_day/5) is true when today has a daily resting heart rate or HRV value: the
	// watch is not silent even when the night series has no point for lack of overnight coverage.
	PulseToday     bool     `json:"pulse_today,omitempty"`
	SleepNights    []string `json:"sleep_nights"`
	TypicalWakeMin *int     `json:"typical_wake_min"`
	SleepNeedH     *float64 `json:"sleep_need_h"`
	SleepNeedBasis string   `json:"sleep_need_basis,omitempty"`
	// insight_day/2 raw inputs of the sleep need and the typical wake time.
	// SleepGoalH is the effective goal setting (an input, not a calculation).
	// SleepAnchor is the night of the day, else the latest night, even without
	// enough history: it fixes the cohort (source, epoch, algorithm).
	// SleepHistory lists the nights of D-30..D-1, WakeTimes the wake times of
	// the last 14 days.
	// SleepUsual is the usual duration of the anchor night (usual_hours of
	// grid_sleep_days) with the count of its nights. A receipt without it is an older
	// one, whose usual duration dbt takes from SleepHistory.
	SleepGoalH   *float64     `json:"sleep_goal_h,omitempty"`
	SleepUsual   *SleepUsual  `json:"sleep_usual,omitempty"`
	SleepAnchor  *SleepNight  `json:"sleep_anchor,omitempty"`
	SleepHistory []SleepNight `json:"sleep_history,omitempty"`
	WakeTimes    []WakeTime   `json:"wake_times,omitempty"`
	Shown        []Shown      `json:"shown"`

	// NightBaselines (insight_day/7) is the readiness night baseline of resting_hr and hrv for the receipt
	// day and the two days before it: key -> tile date -> baseline (see NightBaseline). The monitor judges
	// those tiles against it instead of the median/MAD of the receipt series. Earlier formulas ignore it.
	NightBaselines map[string]map[string]NightBaseline `json:"night_baselines,omitempty"`
}

// SleepUsual is the stored usual duration; Hours is nil below ten nights.
type SleepUsual struct {
	Hours  *float64 `json:"hours"`
	Nights int      `json:"nights"`
}

// Canonical sorts every list so equal facts give equal JSON, and returns the
// receipt JSON.
func (in *Inputs) Canonical() ([]byte, error) {
	for _, m := range []map[string][]Point{in.Series, in.NightPoints} {
		for _, pts := range m {
			// Stable by date only: several samples of one day keep the order the
			// writer gave them (time order), and dbt keeps the last one. Sorting
			// by value would make "last" the maximum.
			sort.SliceStable(pts, func(i, j int) bool { return pts[i].Date < pts[j].Date })
		}
	}
	sort.Strings(in.SleepNights)
	sort.Strings(in.Provisional)
	sort.SliceStable(in.SleepHistory, func(i, j int) bool { return in.SleepHistory[i].Date < in.SleepHistory[j].Date })
	sort.SliceStable(in.WakeTimes, func(i, j int) bool { return in.WakeTimes[i].Date < in.WakeTimes[j].Date })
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
