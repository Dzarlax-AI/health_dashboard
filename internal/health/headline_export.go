package health

import "fmt"

// HeadlineSeries is the calendar-aligned input of the headline: index 0 is the
// LastDate day, nil is no data. Awake is the LastDate night's awake hours.
type HeadlineSeries struct {
	RHR, HRV, Sleep []*float64
	Awake           *float64
}

// HeadlineSeriesInputs returns the series the headline reads from d. The
// headline_v1 dbt macro takes exactly these arrays.
func HeadlineSeriesInputs(d RawMetrics) HeadlineSeries {
	h := newHeadlineSeries(d)
	return HeadlineSeries{RHR: h.rhr, HRV: h.hrv, Sleep: h.sleep, Awake: h.awake}
}

// ComputeHeadline is the Go headline evaluator. The headline_v1 macro is
// compared against it until the live call sites move to the macro.
func ComputeHeadline(d RawMetrics, ls LangStrings) *HeadlineSignal {
	return computeHeadline(d, ls)
}

// HeadlineFromVerdict renders the localized title and detail of a headline the
// headline_v1 macro decided. key is stress, sleep_debt, stable or
// single_deviation; deviation is above_baseline or below_baseline for the
// last. The decision and every number come from the macro; only wording is
// chosen here.
func HeadlineFromVerdict(key, severity, deviation string, metrics []HeadlineMetricDelta, ls LangStrings) *HeadlineSignal {
	switch key {
	case "stress":
		return &HeadlineSignal{Key: key, Severity: severity, Title: ls["headline_stress_title"],
			Detail: formatStressDetail(metrics, ls), Metrics: metrics}
	case "sleep_debt":
		if len(metrics) == 0 {
			return nil
		}
		return &HeadlineSignal{Key: key, Severity: severity, Title: ls["headline_sleep_debt_title"],
			Detail:  fmt.Sprintf(ls["headline_sleep_debt_detail"], FormatHoursLS(metrics[0].Value, ls)),
			Metrics: metrics}
	case "stable":
		return &HeadlineSignal{Key: key, Severity: severity, Title: ls["headline_stable_title"],
			Detail: ls["headline_stable_detail"]}
	case "single_deviation":
		if len(metrics) == 0 {
			return nil
		}
		best := metrics[0]
		titleKey := "headline_dev_" + best.Metric + "_" + deviation
		if _, ok := ls[titleKey]; !ok {
			titleKey = "headline_dev_generic"
		}
		return &HeadlineSignal{Key: key, Severity: severity, Title: ls[titleKey],
			Detail: formatDeviationDetail(best, severity, ls), Metrics: metrics}
	}
	return nil
}
