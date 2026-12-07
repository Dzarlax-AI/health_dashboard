package storage

import (
	"context"
	"math"
	"testing"
)

// TestDashboardCardCarryFollowsLatestValueRule checks dashboard_card_carry_v1
// against the product rule: a card without a value today shows its latest
// known value with that value's date, never 0 or an average. A measured zero
// counts as today's value only for step_count.
func TestDashboardCardCarryFollowsLatestValueRule(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	f := func(v float64) *float64 { return &v }
	s := func(v string) *string { return &v }
	today, prev := "2031-03-30", s("2031-03-29") // DST change in many zones; dates are text
	type want struct {
		metric, date string
		value, prev  float64
	}
	cases := []struct {
		name string
		in   dashboardCardInput
		want *want
	}{
		{"measured zero steps kept", dashboardCardInput{Metric: "step_count", Today: today, Previous: prev, Measured: f(0), PreviousValue: 8000, CarryDate: prev, CarryValue: f(8000)},
			&want{"step_count", today, 0, 8000}},
		{"null steps carry", dashboardCardInput{Metric: "step_count", Today: today, Previous: prev, PreviousValue: 100, CarryDate: prev, CarryValue: f(100)},
			&want{"step_count", "2031-03-29", 100, 100}},
		{"any metric carries, not only RHR", dashboardCardInput{Metric: "active_energy", Today: today, Previous: prev, PreviousValue: 300, CarryDate: prev, CarryValue: f(300)},
			&want{"active_energy", "2031-03-29", 300, 300}},
		{"carry from days ago keeps its date", dashboardCardInput{Metric: "wrist_temperature", Today: today, Previous: prev, CarryDate: s("2031-03-24"), CarryValue: f(36.4)},
			&want{"wrist_temperature", "2031-03-24", 36.4, 0}},
		{"measured zero HR carries", dashboardCardInput{Metric: "heart_rate", Today: today, Previous: prev, Measured: f(0), PreviousValue: 70, CarryDate: prev, CarryValue: f(70)},
			&want{"heart_rate", "2031-03-29", 70, 70}},
		{"today wins over carry", dashboardCardInput{Metric: "resting_heart_rate", Today: today, Previous: prev, Measured: f(52), PreviousValue: 55, CarryDate: prev, CarryValue: f(55)},
			&want{"resting_heart_rate", today, 52, 55}},
		{"no history dropped", dashboardCardInput{Metric: "respiratory_rate", Today: today, Previous: nil},
			nil},
		{"carry date without value dropped", dashboardCardInput{Metric: "respiratory_rate", Today: today, Previous: prev, CarryDate: prev},
			nil},
		{"zero carry dropped", dashboardCardInput{Metric: "sleep_total", Today: today, Previous: prev, Measured: f(0), CarryDate: prev, CarryValue: f(0)},
			nil},
	}
	var rows []dashboardCardInput
	var expected []want
	for i, c := range cases {
		c.in.Ord = i
		rows = append(rows, c.in)
		if c.want != nil {
			expected = append(expected, *c.want)
		}
		got, err := db.carryDashboardCards(context.Background(), []dashboardCardInput{c.in})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.want == nil {
			if len(got) != 0 {
				t.Errorf("%s: got %+v, want no card", c.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Metric != c.want.metric || got[0].Date != c.want.date ||
			math.Abs(got[0].Value-c.want.value) > 1e-9 || math.Abs(got[0].Prev-c.want.prev) > 1e-9 {
			t.Errorf("%s: got %+v, want %+v", c.name, got, *c.want)
		}
	}
	got, err := db.carryDashboardCards(context.Background(), rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(expected) {
		t.Fatalf("batch: got %d cards %+v, want %d", len(got), got, len(expected))
	}
	for i, w := range expected {
		if got[i].Metric != w.metric || got[i].Date != w.date {
			t.Errorf("batch[%d]: got %+v, want %+v (order must follow ord)", i, got[i], w)
		}
	}
	if empty, err := db.carryDashboardCards(context.Background(), nil); err != nil || empty != nil {
		t.Fatalf("empty input = (%v, %v)", empty, err)
	}
}
