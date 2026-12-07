package storage

import (
	"reflect"
	"testing"

	"health-receiver/internal/health"
)

// The weekly_sleep_analysis macro and Go computeSleepAnalysis read the same
// calendar-aligned arrays (NULL = no data) and must agree.
func TestWeeklySleepSQLMatchesGoOnAlignedNights(t *testing.T) {
	db, done := testDB(t)
	defer done()
	n := func(v float64) *float64 { return &v }
	cases := map[string]health.RawMetrics{
		"night without awake row": {LastDate: "2026-03-10", Daily: []health.DailyHealthMetrics{
			{Date: "2026-03-10", Sleep: n(7), Deep: n(1), REM: n(1.5), Core: n(4.5)},
			{Date: "2026-03-09", Sleep: n(7), Deep: n(1), REM: n(1.5), Core: n(4.5), Awake: n(1.5)},
		}},
		"sparse stages and coarse source": {LastDate: "2026-03-10", Daily: []health.DailyHealthMetrics{
			{Date: "2026-03-10", Sleep: n(6), Unspecified: n(6)},
			{Date: "2026-03-08", Sleep: n(7.25), Deep: n(1.125), REM: n(1.625), Core: n(4.5), Awake: n(0.4)},
			{Date: "2026-03-07", Sleep: n(7), Deep: n(1), Core: n(3)},
			{Date: "2026-02-28", Sleep: n(5), Deep: n(2), REM: n(1), Core: n(2), Awake: n(2)},
		}},
		"only older nights": {LastDate: "2026-03-10", Daily: []health.DailyHealthMetrics{
			{Date: "2026-03-10", Steps: n(1000)},
			{Date: "2026-02-20", Sleep: n(8), Deep: n(1), REM: n(2), Core: n(5)},
		}},
		"efficiency asleep over in bed": {LastDate: "2026-03-10", Daily: []health.DailyHealthMetrics{
			{Date: "2026-03-10", Sleep: n(7), Deep: n(1), REM: n(1.5), Core: n(4.5), Awake: n(1)},
		}},
		"no sleep":       {LastDate: "2026-03-10", Daily: []health.DailyHealthMetrics{{Date: "2026-03-10", Steps: n(10)}}},
		"legacy undated": {Sleep: []float64{8, 0, 7, 8, 7, 7, 8, 16}, Deep: []float64{2, 0}, Awake: []float64{0.89}, REM: []float64{1.005}},
	}
	for name, d := range cases {
		_, got, _, _, err := db.briefingMetrics(t.Context(), &d, "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := health.ComputeBriefingWithTrends(d, "en", nil, nil).Sleep
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: sql %+v go %+v", name, got, want)
		}
	}
	d := cases["efficiency asleep over in bed"]
	if _, got, _, _, _ := db.briefingMetrics(t.Context(), &d, ""); got == nil || got.Efficiency != 87.5 {
		t.Fatalf("sql efficiency = %+v, want 87.5", got)
	}
}
