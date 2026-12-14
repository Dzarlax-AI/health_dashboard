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
			Sleep: rise(7)}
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
	if _, stale := trends["resting_heart_rate"]; stale || h.Has7 || !h.Has30 || h.Pct30 != 100 || trends["step_count"].Pct30 != -100 {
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
