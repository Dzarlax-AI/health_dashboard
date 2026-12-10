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

// HeadlineNightSeries is the input of the headline of readiness formula 5 (headline_v2): the night heart
// rate and HRV series of the receipt (one cohort, newest first, the 30 calendar days D-29..D) plus the
// calendar-aligned sleep series and the awake hours of the night of D. Sleep and Awake are those of
// HeadlineSeries; the heart rate and HRV day series are not read.
type HeadlineNightSeries struct {
	Date              string // D, the last date
	NightHR, NightHRV []NightValue
	Sleep             []*float64
	Awake             *float64
}

// HeadlineNightInputs returns the series the formula 5 headline reads from d. The headline_v2 dbt macro
// takes exactly these values.
func HeadlineNightInputs(d RawMetrics) HeadlineNightSeries {
	h := newHeadlineSeries(d)
	out := HeadlineNightSeries{Date: d.LastDate, NightHR: d.NightHR, NightHRV: d.NightHRV, Sleep: h.sleep, Awake: h.awake}
	if out.NightHR == nil {
		out.NightHR = []NightValue{}
	}
	if out.NightHRV == nil {
		out.NightHRV = []NightValue{}
	}
	return out
}

// HeadlineFromVerdict renders the localized title and detail of a headline the
// headline_v1 or headline_v2 macro decided. key is stress, sleep_debt, stable or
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
		titleKey := headlineDeviationTitleKey(best.Metric, deviation, ls)
		return &HeadlineSignal{Key: key, Severity: severity, Title: ls[titleKey],
			Detail: formatDeviationDetail(best, severity, ls), Metrics: metrics}
	}
	return nil
}

// headlineDeviationTitleKey picks the title text of a single deviation. The night heart rate of formula 5
// (night_heart_rate) uses its own text when the copy has one and the resting heart rate text until then.
func headlineDeviationTitleKey(metric, deviation string, ls LangStrings) string {
	for _, m := range []string{metric, headlineTextMetric(metric)} {
		if key := "headline_dev_" + m + "_" + deviation; ls[key] != "" {
			return key
		}
	}
	return "headline_dev_generic"
}

// headlineTextMetric is the metric whose existing text stands in for a formula 5 metric that has no text of
// its own yet.
func headlineTextMetric(metric string) string {
	if metric == "night_heart_rate" {
		return "resting_heart_rate"
	}
	return metric
}
