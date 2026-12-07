package health

import "testing"

func TestLatestDateFollowsTheDayOfIndexZero(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	d := RawMetrics{
		LastDate: "2026-12-07",
		Daily: []DailyHealthMetrics{
			{Date: "2026-12-07", Steps: f(100)},
			{Date: "2026-12-06", Steps: f(9000), RHR: f(55)},
			{Date: "2026-12-05", RHR: f(54), HRV: f(40)},
		},
		NightSleepByDate: []DatedSample{{Date: "2026-12-06", Val: 7}},
	}
	for metric, want := range map[string]string{
		"step_count":             "2026-12-07",
		"resting_heart_rate":     "2026-12-06",
		"heart_rate_variability": "2026-12-05",
		"night_sleep_total":      "2026-12-06",
		"respiratory_rate":       "",
	} {
		if got := d.LatestDate(metric); got != want {
			t.Errorf("LatestDate(%s) = %q, want %q", metric, got, want)
		}
	}
}

func TestRecoverySectionShowsLatestValueNotAverage(t *testing.T) {
	var hrv, rhr []float64
	var rows []DailyHealthMetrics
	for i := 0; i < 12; i++ {
		day := daysBefore("2026-12-07", i)
		v, r := 40.0, 60.0
		if i == 0 {
			v, r = 80, 50
		}
		hrv, rhr = append(hrv, v), append(rhr, r)
		rows = append(rows, DailyHealthMetrics{Date: day, HRV: &v, RHR: &r})
	}
	// The newest row is two days old.
	rows = rows[2:]
	hrv, rhr = hrv[2:], rhr[2:]
	sec := scoreRecovery(RawMetrics{LastDate: "2026-12-07", Daily: rows, HRV: hrv, RHR: rhr}, GetStrings("en"))
	if sec == nil || len(sec.Details) < 1 {
		t.Fatalf("no recovery details: %+v", sec)
	}
	for _, d := range sec.Details {
		if d.AsOf != "2026-12-05" {
			t.Errorf("%s as_of = %q, want 2026-12-05", d.Label, d.AsOf)
		}
	}
	if sec.Details[0].Value != "40 ms" {
		t.Errorf("HRV value = %q, want the latest day's 40 ms", sec.Details[0].Value)
	}
}
