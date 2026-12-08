package health

import "time"

// Formula 5 (night window) additions to the readiness briefing. Everything here is optional response
// information: it never changes a score, a cap or a serving state, and a missing night yields no value
// (never a 0, an average or a penalty).

// readinessNightMinBaseline is the number of baseline nights (D-29..D-7, one cohort) a night channel needs
// before its value counts; it mirrors MIN_BASELINE_NIGHTS of readiness_score_v5.
const readinessNightMinBaseline = 7

// nightValueOn returns the night of date from a newest-first series, nil when the series has none for it.
func nightValueOn(series []NightValue, date string) *NightValue {
	for i := range series {
		if series[i].Date == date {
			return &series[i]
		}
	}
	return nil
}

// NightBaselineWarming lists the night channels ("hrv", "rhr") that have the night of date but fewer
// than the minimum baseline nights of the same cohort (device, epoch, method) dated D-29..D-7.
// The result is sorted hrv, rhr and empty when no channel is warming up.
func NightBaselineWarming(date string, hr, hrv []NightValue) []string {
	var out []string
	for _, ch := range []struct {
		key    string
		series []NightValue
	}{{"hrv", hrv}, {"rhr", hr}} {
		today := nightValueOn(ch.series, date)
		if today == nil {
			continue
		}
		n := 0
		for _, v := range ch.series {
			if v.Date <= date && daysBetweenISO(v.Date, date) >= 7 && daysBetweenISO(v.Date, date) <= 29 &&
				v.Device == today.Device && v.Epoch == today.Epoch && v.Method == today.Method {
				n++
			}
		}
		if n < readinessNightMinBaseline {
			out = append(out, ch.key)
		}
	}
	return out
}

// NightBasis returns the component counts and the basis label of a score over used of total components.
// A day without a score has no basis.
func NightBasis(used, total int, hasScore bool) (*int, *int, string) {
	if !hasScore || total <= 0 {
		return nil, nil, ""
	}
	basis := ReadinessBasisPartial
	if used >= total {
		basis = ReadinessBasisFull
	}
	return &used, &total, basis
}

// setNightReadinessInfo fills the formula 5 optional fields of a briefing: component basis, baseline
// warming and the latest night values of the channels. It does nothing for a day-series readiness.
func setNightReadinessInfo(resp *BriefingResponse, d RawMetrics, p *ReadinessProjection) {
	if resp == nil || !d.NightWindow {
		return
	}
	resp.LatestNightHR = d.LatestNightHR.Transport()
	resp.LatestNightHRV = d.LatestNightHRV.Transport()
	resp.ReadinessBaselineWarming = NightBaselineWarming(d.LastDate, d.NightHR, d.NightHRV)
	if p != nil && p.HasScore() {
		resp.ReadinessComponentsUsed, resp.ReadinessComponentsTotal, resp.ReadinessComponentsBasis =
			NightBasis(len(p.ComponentsPresent), 3, true)
	}
}

// decorateNightComponents marks the HRV and heart-rate component summaries of a formula 5 day with their
// night facts. A night HRV with three samples is a normal value: its confidence is final and the machine
// quality "limited" is kept apart in Quality only.
func decorateNightComponents(components []ReadinessComponentSummary, d RawMetrics) {
	if !d.NightWindow {
		return
	}
	for i := range components {
		var series []NightValue
		quality := ""
		switch components[i].Metric {
		case "heart_rate_variability":
			series, quality = d.NightHRV, d.NightHRVQuality
		case "resting_heart_rate":
			series = d.NightHR
		default:
			continue
		}
		c := &components[i]
		c.Window = ReadinessWindowNight
		if c.Present && c.Confidence == ReadinessConfidenceProvisional && c.Freshness == ReadinessFreshnessOK {
			c.Confidence = ReadinessConfidenceFinal
		}
		if night := nightValueOn(series, d.LastDate); night != nil {
			cov := night.CoverageH
			c.NightDate, c.CoverageH, c.Device, c.SampleCount = night.Date, &cov, night.Device, night.N
			if c.Metric == "heart_rate_variability" {
				c.Quality = quality
			}
		}
	}
}

// daysBetweenISO is the whole calendar days from a to b (both YYYY-MM-DD); an unparsable date is far away.
func daysBetweenISO(a, b string) int {
	ta, errA := time.Parse("2006-01-02", a)
	tb, errB := time.Parse("2006-01-02", b)
	if errA != nil || errB != nil {
		return -1
	}
	return int(tb.Sub(ta).Hours() / 24)
}

// MarkNightEvidence tags the HRV and heart-rate readiness evidence of a formula 5 day as night values. The
// evidence classifier calls an HRV of fewer than four samples provisional, but a night HRV needs three
// samples to exist at all, so a present night value is final; the readers that gate on provisional HRV
// (serving state, narrative facts) then do not treat three samples as thin.
func MarkNightEvidence(d *RawMetrics) {
	if d == nil || !d.NightWindow || d.ReadinessEvidence == nil {
		return
	}
	for _, c := range []*ReadinessComponentEvidence{&d.ReadinessEvidence.HRV, &d.ReadinessEvidence.RHR} {
		c.Window = ReadinessWindowNight
		if c.Present && c.Freshness == ReadinessFreshnessOK && c.Confidence == ReadinessConfidenceProvisional {
			c.Confidence = ReadinessConfidenceFinal
		}
	}
}

// usesNightReadiness reports whether the briefing's readiness components come from the night window.
func usesNightReadiness(resp *BriefingResponse) bool {
	if resp == nil {
		return false
	}
	for _, c := range resp.ReadinessComponents {
		if c.Window == ReadinessWindowNight {
			return true
		}
	}
	return false
}
