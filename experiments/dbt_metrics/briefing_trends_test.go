package dbtmetrics

import (
	"regexp"
	"strconv"
	"testing"
)

// The card trend status colours a change as positive or negative only for a metric whose catalog good_direction
// is higher_better (1) or lower_better (-1); a target band or neutral metric is always neutral (science audit
// stage 7, baselines F26). The macro lists the directions; this keeps the list equal to the catalog.
func TestBriefingTrendDirectionsFollowCatalog(t *testing.T) {
	listed := map[string]int{}
	for _, m := range regexp.MustCompile(`when '([a-z_]+)' then (-?1)`).FindAllStringSubmatch(BriefingMetricTrendsSQL, -1) {
		v, _ := strconv.Atoi(m[2])
		listed[m[1]] = v
	}
	cards := map[string]string{ // card metric -> catalog entry
		"step_count": "step_count", "resting_heart_rate": "resting_heart_rate",
		"heart_rate_variability": "heart_rate_variability", "respiratory_rate": "respiratory_rate",
		"sleep_total": "sleep_total", "night_sleep_total": "sleep_total",
	}
	for metric, id := range cards {
		entry, ok := Presentation().Resolve(id)
		if !ok {
			t.Fatalf("%s: no catalog entry %s", metric, id)
		}
		want := map[string]int{"higher_better": 1, "lower_better": -1}[entry.GoodDirection]
		if got := listed[metric]; got != want {
			t.Errorf("%s (good_direction %s): macro direction %d, want %d", metric, entry.GoodDirection, got, want)
		}
	}
	for metric := range listed {
		if _, ok := cards[metric]; !ok {
			t.Errorf("macro lists %s, which is not a card metric", metric)
		}
	}
}
