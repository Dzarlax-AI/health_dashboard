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
	for i := 0; i < 16; i++ {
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

// The section is judged by the night values the readiness score is counted from, by calendar
// distance, never by the day averages next to them.
func TestRecoverySectionReadsTheNights(t *testing.T) {
	d := RawMetrics{LastDate: "2026-12-07", NightWindow: true, HRV: repeated(20, 30), RHR: repeated(20, 70)}
	for i := 1; i < 20; i++ { // no night of the last date
		hrv, hr := 50.0, 55.0
		if i < 7 {
			hrv, hr = 70, 50
		}
		d.NightHRV = append(d.NightHRV, NightValue{Date: daysBefore("2026-12-07", i), Value: hrv})
		d.NightHR = append(d.NightHR, NightValue{Date: daysBefore("2026-12-07", i), Value: hr})
	}
	sec := scoreRecovery(d, GetStrings("en"))
	if sec == nil || sec.Status != "good" || len(sec.Details) != 2 {
		t.Fatalf("section = %+v", sec)
	}
	if got := sec.Details[1]; got.Label != "Heart rate in sleep" || got.Value != "50 bpm" || got.AsOf != "2026-12-06" {
		t.Fatalf("night heart rate = %+v", got)
	}
	// Six baseline nights are not a norm: the readiness score has no such component either.
	d.NightHRV, d.NightHR = d.NightHRV[:12], d.NightHR[:12]
	if sec := scoreRecovery(d, GetStrings("en")); sec == nil || sec.Status != "" {
		t.Fatalf("judged without a norm: %+v", sec)
	}
}

func repeated(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}
