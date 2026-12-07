package health

import "testing"

// Without a macro trend a card shows the latest value with its date and no
// trend text or status; Go never computes a trend of its own.
func TestMetricCardWithoutMacroTrendShowsLatestValueAndDate(t *testing.T) {
	d := RawMetrics{
		LastDate: "2026-12-07",
		Steps:    []float64{9000, 5000, 5200, 4800, 5100, 5000, 4900, 5000, 5100},
		Daily:    []DailyHealthMetrics{{Date: "2026-12-06", Steps: ptrFloat(9000)}},
	}
	for _, trends := range []map[string]MetricTrend{nil, {}, {"heart_rate_variability": {Pct7: 3, Has7: true}}} {
		var steps *MetricCard
		cards := buildMetricCards(d, GetStrings("en"), trends)
		for i := range cards {
			if cards[i].Metric == "step_count" {
				steps = &cards[i]
			}
		}
		if steps == nil {
			t.Fatalf("no steps card in %+v", cards)
		}
		if steps.Value != "9,000" && steps.Value != "9000" {
			t.Fatalf("value = %q, want the latest value", steps.Value)
		}
		if steps.AsOf != "2026-12-06" {
			t.Fatalf("as of = %q, want the date of the latest value", steps.AsOf)
		}
		if steps.TrendPct != 0 || steps.Trend7dPct != 0 || steps.TrendLabel != "" || steps.Trend7dLabel != "" ||
			steps.TrendStatus != "" || steps.Trend7dStatus != "" || steps.Trend30dStatus != "" {
			t.Fatalf("a Go-computed trend leaked into the card: %+v", *steps)
		}
	}
}

func ptrFloat(v float64) *float64 { return &v }
