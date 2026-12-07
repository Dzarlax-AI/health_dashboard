package storage

import (
	"testing"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// The weekly_sleep_analysis macro reads calendar-aligned arrays (NULL = no
// data) and must reproduce the results pinned from the former Go
// computeSleepAnalysis (golden fixture weekly_sleep_analysis.json).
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
		"no sleep": {LastDate: "2026-03-10", Daily: []health.DailyHealthMetrics{{Date: "2026-03-10", Steps: n(10)}}},
		"legacy zero night and time-in-bed efficiency": {Sleep: []float64{5, 0, 7}, Deep: []float64{1, 0, 1.4}, REM: []float64{1, 0, 1.5}, Awake: []float64{6, 0, 0.2}},
		"legacy undated": {Sleep: []float64{8, 0, 7, 8, 7, 7, 8, 16}, Deep: []float64{2, 0}, Awake: []float64{0.89}, REM: []float64{1.005}},
	}
	var golden map[string]*health.SleepAnalysis
	goldenfix.Read(t, "weekly_sleep_analysis.json", &golden)
	for name, d := range cases {
		_, got, _, _, err := db.briefingMetrics(t.Context(), &d, "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want, ok := golden[name]
		if !ok {
			t.Fatalf("%s: no golden result", name)
		}
		if (got == nil) != (want == nil) {
			t.Fatalf("%s: sql %+v golden %+v", name, got, want)
		}
		goldenfix.Check(t, name, got, want)
	}
	d := cases["efficiency asleep over in bed"]
	if _, got, _, _, _ := db.briefingMetrics(t.Context(), &d, ""); got == nil || got.Efficiency != 87.5 {
		t.Fatalf("sql efficiency = %+v, want 87.5", got)
	}
}

// Dated rows as the storage reader builds them (calendar-aligned nights,
// structural zero awake, mixed sources and gaps), pinned from the former Go
// computeSleepAnalysis in weekly_sleep_cases.json.
func TestWeeklySleepSQLMatchesGoldenOnReaderMetrics(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var cases []struct {
		Name string
		Raw  health.RawMetrics
		Want *health.SleepAnalysis
	}
	goldenfix.Read(t, "weekly_sleep_cases.json", &cases)
	if len(cases) == 0 {
		t.Fatal("empty fixture")
	}
	for _, c := range cases {
		d := c.Raw
		_, got, _, _, err := db.briefingMetrics(t.Context(), &d, "")
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if (got == nil) != (c.Want == nil) {
			t.Fatalf("%s: sql %+v golden %+v", c.Name, got, c.Want)
		}
		goldenfix.Check(t, c.Name, got, c.Want)
	}
}
