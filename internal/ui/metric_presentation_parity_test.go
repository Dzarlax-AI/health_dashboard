package ui

import (
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/storage"
)

// The presentation catalog is about to become the source of colour tokens and
// chart axes. Until that switch, it must agree with the Go values served
// today, so the switch is byte-identical.

func TestMetricPresentationMatchesSectionColorTokens(t *testing.T) {
	catalog := dbtmetrics.Presentation()
	seen := 0
	for section, meta := range sectionMeta {
		for _, chart := range meta.Charts {
			var ids []string
			switch {
			case chart.Metric != "":
				ids = []string{storage.CanonicalMetricName(chart.Metric)}
			case chart.ID == "sc-ready":
				ids = []string{"readiness"}
			case chart.ID == "sc-sleep":
				ids = []string{"sleep_deep", "sleep_rem", "sleep_core", "sleep_awake", "sleep_unspecified"}
			default:
				continue
			}
			for _, id := range ids {
				entry, ok := catalog.Entry(id)
				if !ok {
					t.Errorf("section %s chart %s: %q is not in the presentation catalog", section, chart.ID, id)
					continue
				}
				seen++
				if entry.ColorToken != chart.ColorToken {
					t.Errorf("section %s chart %s: catalog color_token %q for %s, Go serves %q",
						section, chart.ID, entry.ColorToken, id, chart.ColorToken)
				}
			}
		}
	}
	if seen < 10 {
		t.Fatalf("only %d chart/entry pairs compared", seen)
	}
}

func TestMetricPresentationMatchesAxisHints(t *testing.T) {
	catalog := dbtmetrics.Presentation()
	for _, id := range catalog.IDs() {
		entry, _ := catalog.Entry(id)
		if entry.Kind != "metric" {
			continue
		}
		lo, hi, ok := storage.MetricAxisHint(id)
		switch {
		case entry.AxisHint == nil && ok:
			t.Errorf("%s: Go serves axis %v-%v, catalog has no axis_hint", id, lo, hi)
		case entry.AxisHint != nil && !ok:
			t.Errorf("%s: catalog axis_hint %v-%v, Go serves none", id, entry.AxisHint.Min, entry.AxisHint.Max)
		case entry.AxisHint != nil && (entry.AxisHint.Min != lo || entry.AxisHint.Max != hi):
			t.Errorf("%s: catalog axis_hint %v-%v, Go serves %v-%v", id, entry.AxisHint.Min, entry.AxisHint.Max, lo, hi)
		}
	}
}
