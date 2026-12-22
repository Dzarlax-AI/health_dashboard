package health

import (
	"encoding/json"
	"flag"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// The week shifts of breathing and wrist temperature used to be briefing
// alerts computed here (alerts.go, deleted with insights.go: decision D2).
// They are now findings of insight_day computed by dbt (policy week_shift in
// metric_presentation.yml, model insight_candidates_v1). This file keeps the
// old Go rule as the oracle: it decides which synthetic series must produce
// a finding and writes the scenarios with its verdicts to a fixture that
// experiments/dbt_metrics/scripts/test_insight_day.py replays through the real
// dbt models. TestWeekShiftOracleFixture fails when the fixture is stale; run
// `go test ./internal/health -run TestWeekShiftOracleFixture -update-week-shift`
// after changing a scenario.
var updateWeekShift = flag.Bool("update-week-shift", false, "rewrite the week shift oracle fixture")

const weekShiftFixture = "../../experiments/dbt_metrics/fixtures/week_shift_oracle.json"

// oracleAlertMinRecentDays is the calendar coverage a 7-day alert window needs
// (the former alertMinRecentDays).
const oracleAlertMinRecentDays = 4

// oracleAlertMinBaselineDays is the nights a baseline needs, the same as the norm
// of a device (it was 2 until the vitals came from one device: the first nights
// of a new one made a shift of their own).
const oracleAlertMinBaselineDays = 7

// oracleWeekShift is the pre-D2 rule from computeAlerts: the last 7
// calendar days ending at the last date against days 8-30; recent coverage,
// baseline coverage and the readiness baseline's total history; a flat
// baseline (zero SD) stays silent. Values <= 0 are missing.
func oracleWeekShift(d RawMetrics, legacy []float64, pick func(DailyHealthMetrics) *float64) bool {
	recent, baseline := splitAligned(alignedMetric(d, alignedWindowDays, legacy, pick))
	if !(len(recent) >= oracleAlertMinRecentDays && len(baseline) >= oracleAlertMinBaselineDays && len(recent)+len(baseline) >= minBaseline+2) {
		return false
	}
	baselineAvg := avg(baseline)
	baselineSD := stddev(baseline)
	return baselineSD > 0 && math.Abs(avg(recent)-baselineAvg) > 2*baselineSD
}

type weekShiftScenario struct {
	Name   string `json:"name"`
	Metric string `json:"metric"` // respiratory_rate or wrist_temp
	// Points are [offset, value]: offset 0 is the last day, newest first.
	Points [][2]float64 `json:"points"`
	Fires  bool         `json:"fires"`
	// Direction is "above" or "below" when Fires.
	Direction string `json:"direction,omitempty"`
}

var weekShiftWobble = []float64{0, 0.6, -0.6, 1, -1, 0.3, -0.3}

// weekShiftSeries returns the values of offsets from..to (inclusive, from the
// older end) as base + wobble*amp, with the recent offsets (< 7) replaced by
// recent(offset) when given. omit lists offsets without a value.
func weekShiftSeries(base, amp float64, oldest int, recent func(int) float64, omit ...int) [][2]float64 {
	skip := map[int]bool{}
	for _, o := range omit {
		skip[o] = true
	}
	var out [][2]float64
	for o := 0; o <= oldest; o++ {
		if skip[o] {
			continue
		}
		v := base + weekShiftWobble[o%7]*amp
		if recent != nil && o < 7 {
			v = recent(o)
		}
		out = append(out, [2]float64{float64(o), v})
	}
	return out
}

func weekShiftScenarios() []weekShiftScenario {
	type metric struct {
		key       string
		base, amp float64
	}
	var out []weekShiftScenario
	for _, m := range []metric{{"respiratory_rate", 15, 0.4}, {"wrist_temp", 35.8, 0.1}} {
		// baseline statistics of offsets 7..29 for the edge scenarios
		var baseline []float64
		for o := 7; o <= 29; o++ {
			baseline = append(baseline, m.base+weekShiftWobble[o%7]*m.amp)
		}
		mean, sd := avg(baseline), stddev(baseline)
		flat := func(v float64) func(int) float64 { return func(int) float64 { return v } }
		add := func(name string, points [][2]float64) {
			// Round to 1e-9: arm64 fuses multiply-add (FMA) and amd64 does not,
			// so unrounded values differ in the last bit between machines and
			// the committed fixture would be stale on one of them.
			for i := range points {
				points[i][1] = math.Round(points[i][1]*1e9) / 1e9
			}
			out = append(out, weekShiftScenario{Name: m.key + "/" + name, Metric: m.key, Points: points})
		}
		add("steady", weekShiftSeries(m.base, m.amp, 29, nil))
		add("shift_up", weekShiftSeries(m.base, m.amp, 29, flat(m.base+8*sd)))
		add("shift_down", weekShiftSeries(m.base, m.amp, 29, flat(m.base-8*sd)))
		add("edge_below_2sd", weekShiftSeries(m.base, m.amp, 29, flat(mean+1.98*sd)))
		add("edge_above_2sd", weekShiftSeries(m.base, m.amp, 29, flat(mean+2.02*sd)))
		add("edge_2sd_down_fires", weekShiftSeries(m.base, m.amp, 29, flat(mean-2.02*sd)))
		add("edge_2sd_down_silent", weekShiftSeries(m.base, m.amp, 29, flat(mean-1.98*sd)))
		// today has no value: the week still stands on six days
		add("today_missing", weekShiftSeries(m.base, m.amp, 29, flat(m.base+8*sd), 0))
		add("today_and_yesterday_missing", weekShiftSeries(m.base, m.amp, 29, flat(m.base+8*sd), 0, 1))
		// recent coverage: 4 days fire, 3 do not
		add("recent_4_days", weekShiftSeries(m.base, m.amp, 29, flat(m.base+8*sd), 0, 1, 2))
		add("recent_3_days", weekShiftSeries(m.base, m.amp, 29, flat(m.base+8*sd), 0, 1, 2, 3))
		// baseline coverage: recent 7 + baseline 7 fires, baseline 6 or 2 does not
		add("baseline_7_days", weekShiftSeries(m.base, m.amp, 13, flat(m.base+8*sd)))
		add("baseline_6_days", weekShiftSeries(m.base, m.amp, 12, flat(m.base+8*sd)))
		add("baseline_2_days", weekShiftSeries(m.base, m.amp, 8, flat(m.base+8*sd)))
		// the least of both: recent 4 + baseline 7 fires, recent 4 + baseline 5 does not
		add("total_11_days", weekShiftSeries(m.base, m.amp, 13, flat(m.base+8*sd), 0, 1, 2))
		add("total_9_days", weekShiftSeries(m.base, m.amp, 11, flat(m.base+8*sd), 0, 1, 2))
		// a flat baseline has no spread: no finding however far the week moves
		// (an exactly representable level: an inexact one leaves a rounding
		// residue that reads as a tiny non-zero spread in any float engine)
		level := math.Round(m.base)
		add("flat_baseline", weekShiftSeries(level, 0, 29, flat(level+3)))
		// stale data: the last readings are ten days old
		var stale [][2]float64
		for _, p := range weekShiftSeries(m.base, m.amp, 29, func(int) float64 { return 0 }) {
			if p[0] >= 10 {
				if p[0] < 17 {
					p[1] = m.base + 8*sd
				}
				stale = append(stale, p)
			}
		}
		add("stale_ten_days", stale)
		// the same pattern ending at the last date still fires
		add("current_pattern", weekShiftSeries(m.base, m.amp, 19, flat(m.base+8*sd)))
		// non-positive readings are missing
		zeros := weekShiftSeries(m.base, m.amp, 29, flat(m.base+8*sd))
		for i := range zeros {
			if zeros[i][0] < 3 {
				zeros[i][1] = 0
			}
		}
		add("zeros_are_missing", zeros)
		// sparse baseline: every third day only
		var sparse [][2]float64
		for _, p := range weekShiftSeries(m.base, m.amp, 29, flat(m.base+8*sd)) {
			if p[0] < 7 || int(p[0])%3 == 0 {
				sparse = append(sparse, p)
			}
		}
		add("sparse_baseline", sparse)
		// outside the 30-day window changes nothing
		add("older_than_30_days_ignored", append(weekShiftSeries(m.base, m.amp, 29, nil), [2]float64{31, m.base + 50*sd}, [2]float64{40, m.base - 50*sd}))
	}
	return out
}

func oracleScenarioFires(s weekShiftScenario, last string) (bool, string) {
	day, _ := time.Parse(time.DateOnly, last)
	var rows []DailyHealthMetrics
	var legacy []float64
	for _, p := range s.Points {
		v := p[1]
		row := DailyHealthMetrics{Date: day.AddDate(0, 0, -int(p[0])).Format(time.DateOnly)}
		if s.Metric == "respiratory_rate" {
			row.Resp = &v
		} else {
			row.WristTemp = &v
		}
		rows = append(rows, row)
		if v > 0 {
			legacy = append(legacy, v)
		}
	}
	d := RawMetrics{LastDate: last, Daily: rows}
	var fires bool
	if s.Metric == "respiratory_rate" {
		d.Resp = legacy
		fires = oracleWeekShift(d, d.Resp, func(r DailyHealthMetrics) *float64 { return r.Resp })
	} else {
		d.WristTemp = legacy
		fires = oracleWeekShift(d, d.WristTemp, func(r DailyHealthMetrics) *float64 { return r.WristTemp })
	}
	if !fires {
		return false, ""
	}
	recent, baseline := splitAligned(alignedMetric(d, alignedWindowDays, legacy, func(r DailyHealthMetrics) *float64 {
		if s.Metric == "respiratory_rate" {
			return r.Resp
		}
		return r.WristTemp
	}))
	if avg(recent) > avg(baseline) {
		return true, "above"
	}
	return true, "below"
}

func TestWeekShiftOracleFixture(t *testing.T) {
	scenarios := weekShiftScenarios()
	fired := 0
	for i := range scenarios {
		scenarios[i].Fires, scenarios[i].Direction = oracleScenarioFires(scenarios[i], "2026-06-15")
		if scenarios[i].Fires {
			fired++
		}
	}
	// The scenarios must exercise both outcomes in both directions.
	if fired < 8 || fired > len(scenarios)-8 {
		t.Fatalf("%d of %d scenarios fire: the set no longer covers both sides", fired, len(scenarios))
	}
	want := map[string]struct {
		fires     bool
		direction string
	}{
		"respiratory_rate/steady": {}, "respiratory_rate/shift_up": {true, "above"}, "respiratory_rate/shift_down": {true, "below"},
		"respiratory_rate/edge_below_2sd": {}, "respiratory_rate/edge_above_2sd": {true, "above"},
		"respiratory_rate/edge_2sd_down_silent": {}, "respiratory_rate/edge_2sd_down_fires": {true, "below"},
		"respiratory_rate/today_missing": {true, "above"}, "respiratory_rate/recent_4_days": {true, "above"},
		"respiratory_rate/recent_3_days": {}, "respiratory_rate/baseline_7_days": {true, "above"}, "respiratory_rate/baseline_6_days": {},
		"respiratory_rate/baseline_2_days": {}, "respiratory_rate/total_11_days": {true, "above"}, "respiratory_rate/total_9_days": {},
		"respiratory_rate/flat_baseline": {}, "respiratory_rate/stale_ten_days": {}, "respiratory_rate/current_pattern": {true, "above"},
		"respiratory_rate/older_than_30_days_ignored": {},
	}
	for _, s := range scenarios {
		if w, ok := want[s.Name]; ok && (w.fires != s.Fires || w.direction != s.Direction) {
			t.Errorf("oracle %s = %v %q, want %v %q", s.Name, s.Fires, s.Direction, w.fires, w.direction)
		}
	}
	got, err := json.MarshalIndent(map[string]any{"day": "2026-06-15", "scenarios": scenarios}, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.FromSlash(weekShiftFixture)
	if *updateWeekShift {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if json.Unmarshal(have, &a) != nil || json.Unmarshal(got, &b) != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("%s is stale: run go test ./internal/health -run TestWeekShiftOracleFixture -update-week-shift", weekShiftFixture)
	}
}
