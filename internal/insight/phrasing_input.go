package insight

import (
	"math"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// MetricEntryID is the presentation catalog entry of a monitor tile key, for
// the catalog texts (plain, so_what) the AI phrasing input carries.
func MetricEntryID(tile string) string { return tileEntry[tile] }

// ObservedText is the display value (with unit) a finding is about, apart from
// the usual range its detail carries: the observed value of a signal, the
// "now" and "before" of a trend, the total of a sleep debt. Empty when the
// finding has no single observed value.
func ObservedText(lang string, f ResultFinding) string {
	r := renderer{c: dbtmetrics.Presentation(), lang: lang}
	metric := ""
	if len(f.Metrics) > 0 {
		metric = f.Metrics[0]
	}
	switch {
	case f.Kind == "signal" && metric != "":
		if v, ok := Float(f.Values, "value"); ok {
			return r.valueText(metric, v)
		}
	case f.Kind == "trend_positive" && metric != "":
		now, ok1 := Float(f.Values, "now")
		before, ok2 := Float(f.Values, "before")
		if ok1 && ok2 {
			return r.valueText(metric, now) + "; " + r.valueText(metric, before)
		}
	case f.FindingKey == "sleep_debt_3n":
		if total, ok := Float(f.Values, "total_min"); ok {
			return Duration(lang, math.Abs(total)/60)
		}
	}
	return ""
}
