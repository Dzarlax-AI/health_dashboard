package storage

import (
	"context"
	"math"
	"testing"
)

// goCarryOracle is the removed Go loop of writeDashboardSnapshot (queries.go).
func goCarryOracle(rows []dashboardCardInput) []CardData {
	var out []CardData
	for _, r := range rows {
		var value float64
		cardDate := r.Today
		if r.Measured != nil {
			value = *r.Measured
		}
		if value == 0 && (r.Metric == "resting_heart_rate" || r.Metric == "wrist_temperature") && r.PreviousValue != 0 {
			value = r.PreviousValue
			if r.Previous != nil {
				cardDate = *r.Previous
			}
		}
		if value == 0 && (r.Metric != "step_count" || r.Measured == nil) {
			continue
		}
		out = append(out, CardData{Metric: r.Metric, Value: value, Prev: r.PreviousValue, Date: cardDate})
	}
	return out
}

func TestDashboardCardCarryMatchesGoLoop(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	f := func(v float64) *float64 { return &v }
	s := func(v string) *string { return &v }
	today, prev := "2031-03-30", s("2031-03-29") // DST change in many zones; dates are text
	rows := []dashboardCardInput{
		{Metric: "step_count", Today: today, Previous: prev, Measured: f(0), PreviousValue: 8000}, // measured zero kept
		{Metric: "active_energy", Today: today, Previous: prev, PreviousValue: 300},               // no value today: dropped
		{Metric: "resting_heart_rate", Today: today, Previous: prev, PreviousValue: 55},           // carried, previous date
		{Metric: "resting_heart_rate", Today: today, Previous: prev, Measured: f(52), PreviousValue: 55},
		{Metric: "wrist_temperature", Today: today, Previous: nil, PreviousValue: 36.4},               // carried, no previous date
		{Metric: "wrist_temperature", Today: today, Previous: prev, Measured: f(0), PreviousValue: 0}, // nothing to carry
		{Metric: "heart_rate", Today: today, Previous: prev, Measured: f(0), PreviousValue: 70},       // no carry for others
		{Metric: "step_count", Today: today, Previous: prev, PreviousValue: 100},                      // null steps dropped
		{Metric: "sleep_total", Today: today, Previous: prev, Measured: f(7.5), PreviousValue: 6.5},
	}
	for i := range rows {
		rows[i].Ord = i
	}
	for name, in := range map[string][]dashboardCardInput{"mixed": rows, "empty": nil, "first-day": rows[:1]} {
		got, err := db.carryDashboardCards(context.Background(), in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := goCarryOracle(in)
		if len(got) != len(want) {
			t.Fatalf("%s: got %d cards %+v, want %d %+v", name, len(got), got, len(want), want)
		}
		for i := range want {
			if got[i].Metric != want[i].Metric || got[i].Date != want[i].Date || math.Abs(got[i].Value-want[i].Value) > 1e-9 || math.Abs(got[i].Prev-want[i].Prev) > 1e-9 {
				t.Errorf("%s[%d]: sql=%+v oracle=%+v", name, i, got[i], want[i])
			}
		}
	}
}
