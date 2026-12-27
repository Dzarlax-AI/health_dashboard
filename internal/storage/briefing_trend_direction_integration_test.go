package storage

import (
	"encoding/json"
	"testing"

	"health-receiver/internal/health"
)

// Science audit stage 7 (baselines F26): a card colours a rise as positive only where higher is better. Every card
// value rises 20 % against the previous days: steps and HRV are positive, resting heart rate negative, breathing
// and sleep (target bands) neutral. Before, breathing and sleep were positive.
func TestBriefingCardTrendStatusFollowsGoodDirection(t *testing.T) {
	db, done := testDB(t)
	defer done()
	rise := func(base float64) []float64 { // newest first: today 1.2*base, the 10 previous days base
		out := []float64{1.2 * base}
		for i := 0; i < 10; i++ {
			out = append(out, base)
		}
		return out
	}
	for _, night := range []bool{false, true} {
		d := health.RawMetrics{LastDate: "2026-03-31", Steps: rise(8000), RHR: rise(55), HRV: rise(45), Resp: rise(14),
			Sleep: rise(7), SleepUsual: map[string]float64{"2026-03-31": 7}}
		sleepMetric := "sleep_total"
		if night {
			d.NightSleep, sleepMetric = rise(7), "night_sleep_total"
		}
		trends, _, _, _, err := db.briefingMetrics(t.Context(), &d, "")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"step_count": "positive", "heart_rate_variability": "positive",
			"resting_heart_rate": "negative", "respiratory_rate": "neutral", sleepMetric: "neutral"}
		for metric, status := range want {
			tr, ok := trends[metric]
			if !ok || tr.Status7 != status || tr.Status30 != status || tr.Pct7 != 20 {
				t.Errorf("%s: trend %+v (present %v), want status %s at +20 %%", metric, tr, ok, status)
			}
		}
	}
}

func TestBriefingCardCalendarGaps(t *testing.T) {
	db, done := testDB(t)
	defer done()
	v, old, zero := 60., 30., 0.
	d := health.RawMetrics{LastDate: "2026-03-31", HRV: []float64{v, old}, RHR: []float64{old}, Daily: []health.DailyHealthMetrics{{Date: "2026-03-31", HRV: &v, Steps: &zero}, {Date: "2026-03-23", HRV: &old, RHR: &old, Steps: &old}}}
	trends, _, _, _, err := db.briefingMetrics(t.Context(), &d, "")
	if err != nil {
		t.Fatal(err)
	}
	h := trends["heart_rate_variability"]
	if _, stale := trends["resting_heart_rate"]; stale || h.Has7 || h.Has30 {
		t.Fatal(trends)
	}
}

func TestBriefingCardReceiptKeepsCalendarGaps(t *testing.T) {
	x, zero := 40., 0.
	d := &health.RawMetrics{LastDate: "2026-03-31", HRV: []float64{x, x}, Steps: []float64{zero},
		Daily: []health.DailyHealthMetrics{{Date: "2026-03-31", HRV: &x, Steps: &zero}, {Date: "2026-03-23", HRV: &x}}}
	for _, today := range []string{d.LastDate, "2026-04-01"} {
		data, _, err := todayBriefingCapture(&health.BriefingResponse{RawMetrics: d}, today)
		if err != nil {
			t.Fatal(err)
		}
		var packet struct {
			Trends struct{ HRV, Steps []*float64 } `json:"trend_inputs_v2"`
		}
		if err := json.Unmarshal(data, &packet); err != nil {
			t.Fatal(err)
		}
		tr := packet.Trends
		if len(tr.HRV) != 31 || tr.HRV[0] == nil || tr.HRV[1] != nil || tr.HRV[8] == nil {
			t.Fatal("HRV calendar was compacted")
		}
		if today == d.LastDate {
			if len(tr.Steps) != 0 {
				t.Fatal("partial steps leaked into trends")
			}
		} else if len(tr.Steps) == 0 || tr.Steps[0] == nil || *tr.Steps[0] != 0 {
			t.Fatal("lost completed zero")
		}
	}
}

// A change inside the person's own day-to-day spread, or against too few days, is shown without a colour.
func TestBriefingCardColoursOnlyAChangeOverTheSpread(t *testing.T) {
	db, done := testDB(t)
	defer done()
	noisy := []float64{45, 30, 50, 30, 50, 30, 50, 30, 50, 30, 50} // mean 40, SD about 10.5
	for _, c := range []struct {
		name  string
		today float64
		days  int
		want  string
	}{{"inside the spread", 45, 10, "neutral"}, {"over the spread", 60, 10, "positive"}, {"under the spread", 20, 10, "negative"}, {"six days", 60, 6, "neutral"}} {
		hrv := append([]float64{c.today}, noisy[1:1+c.days]...)
		trends, _, _, _, err := db.briefingMetrics(t.Context(), &health.RawMetrics{LastDate: "2026-03-31", HRV: hrv}, "")
		if err != nil {
			t.Fatal(err)
		}
		if tr := trends["heart_rate_variability"]; tr.Status7 != c.want || tr.Status30 != c.want || tr.Pct7 == 0 {
			t.Errorf("%s: %+v, want %s", c.name, tr, c.want)
		}
	}
}

// The second comparison of a card is the usual value every other reader shows: the median of the 28 days before,
// at least 10 of them, and for sleep the stored usual hours, never a mean of the card's own series.
func TestBriefingCardComparesWithTheUsualValue(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hrv := []float64{60, 90, 90, 90}
	for len(hrv) < 29 {
		hrv = append(hrv, 40)
	}
	hrv = append(hrv, 500, 500) // days 29 and 30 before are outside the window
	sleep := make([]float64, 20)
	for i := range sleep {
		sleep[i] = 5
	}
	d := health.RawMetrics{LastDate: "2026-03-31", HRV: hrv, RHR: hrv[:10], NightSleep: sleep}
	for _, usual := range []map[string]float64{nil, {"2026-03-31": 8}} {
		d.SleepUsual = usual
		trends, _, _, _, err := db.briefingMetrics(t.Context(), &d, "")
		if err != nil {
			t.Fatal(err)
		}
		if tr := trends["heart_rate_variability"]; !tr.Has30 || tr.Pct30 != 50 {
			t.Errorf("HRV: %+v, want +50 %% against the median 40", tr)
		}
		if tr := trends["resting_heart_rate"]; tr.Has30 || tr.Pct30 != 0 || tr.Status30 != "neutral" || !tr.Has7 {
			t.Errorf("nine days before are no usual value: %+v", tr)
		}
		if tr := trends["night_sleep_total"]; tr.Has30 != (usual != nil) || usual != nil && tr.Pct30 != -37.5 {
			t.Errorf("sleep with usual %v: %+v", usual, tr)
		}
	}
}
