package storage

import (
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
