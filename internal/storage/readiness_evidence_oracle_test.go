package storage

import "health-receiver/internal/health"

// The Go evidence classification below is the parity oracle of the
// readiness_evidence_v1 macro (readiness_evidence_sql_test.go). Serving reads
// the macro; this copy exists only for the tests.

func buildReadinessEvidence(date string, latest dailyScoreRow, fresh *dayRow) *health.ReadinessEvidenceInput {
	pick := func(freshVal, cachedVal *float64) (*float64, string) {
		if freshVal != nil {
			return freshVal, date
		}
		if cachedVal != nil && latest.date == date {
			return cachedVal, latest.date
		}
		return nil, ""
	}
	// The reader resolves a structural-zero awake (no awake row, stages sum to
	// the total) before the macro; the oracle does the same.
	latest.awake = health.StructuralZeroAwake(latest.slp, latest.deep, latest.rem, latest.core, latest.awake)
	if fresh != nil {
		f := *fresh
		f.awake = health.StructuralZeroAwake(f.slp, f.deep, f.rem, f.core, f.awake)
		fresh = &f
	}
	evidence := &health.ReadinessEvidenceInput{Date: date}
	hrv, hrvDate := pick(nil, latest.hrv)
	if fresh != nil {
		hrv, hrvDate = pick(fresh.hrv, latest.hrv)
	}
	rhr, rhrDate := pick(nil, latest.rhr)
	if fresh != nil {
		rhr, rhrDate = pick(fresh.rhr, latest.rhr)
	}
	slp, slpDate := pick(nil, latest.slp)
	deep, deepDate := pick(nil, latest.deep)
	rem, remDate := pick(nil, latest.rem)
	core, coreDate := pick(nil, latest.core)
	awake, awakeDate := pick(nil, latest.awake)
	resp, respDate := pick(nil, latest.resp)
	if fresh != nil {
		slp, slpDate = pick(fresh.slp, latest.slp)
		deep, deepDate = pick(fresh.deep, latest.deep)
		rem, remDate = pick(fresh.rem, latest.rem)
		core, coreDate = pick(fresh.core, latest.core)
		awake, awakeDate = pick(fresh.awake, latest.awake)
		resp, respDate = pick(fresh.resp, latest.resp)
	}
	// Any other missing awake value is unknown and never imputed (readiness/4).
	evidence.HRV = readinessComponent("heart_rate_variability", date, hrvDate, hrv, sampleCount(fresh, "hrv"), "")
	if evidence.HRV.Present {
		if evidence.HRV.SampleCount >= health.MinSleepWindowHRVSamplesForFullConfidence {
			evidence.HRV.Confidence = health.ReadinessConfidenceFinal
		} else if evidence.HRV.SampleCount >= health.MinUnalignedHRVSamplesForProvisionalUse {
			evidence.HRV.Confidence = health.ReadinessConfidenceProvisional
		} else {
			evidence.HRV.Confidence = health.ReadinessConfidenceProvisional
		}
	}
	evidence.RHR = readinessComponent("resting_heart_rate", date, rhrDate, rhr, sampleCount(fresh, "rhr"), "")
	evidence.OvernightHR = readinessComponent("baseline_hr_overnight", date, latest.date, latest.nightHR, 0, "")
	evidence.SleepDuration = readinessComponent("sleep_total", date, slpDate, slp, 0, "")
	evidence.SleepDeep = readinessComponent("sleep_deep", date, deepDate, deep, 0, "")
	evidence.SleepREM = readinessComponent("sleep_rem", date, remDate, rem, 0, "")
	evidence.SleepCore = readinessComponent("sleep_core", date, coreDate, core, 0, "")
	evidence.SleepAwake = readinessComponent("sleep_awake", date, awakeDate, awake, 0, "")
	evidence.Respiratory = readinessComponent("respiratory_rate", date, respDate, resp, sampleCount(fresh, "resp"), "")
	evidence.SleepQuality = sleepQualityEvidence(date, slpDate, slp, deep, awake)
	return evidence
}

func readinessComponent(metric, evaluatedDate, sourceDate string, value *float64, samples int, missingReason string) health.ReadinessComponentEvidence {
	c := health.ReadinessComponentEvidence{
		Metric:        metric,
		EvaluatedDate: evaluatedDate,
		SourceDate:    sourceDate,
		Value:         value,
		SampleCount:   samples,
		Confidence:    health.ReadinessConfidenceFinal,
	}
	if value == nil || sourceDate == "" {
		c.Freshness = health.ReadinessFreshnessMissing
		c.MissingReason = missingReason
		if c.MissingReason == "" {
			c.MissingReason = "missing_same_day_value"
		}
		return c
	}
	c.Present = true
	if sourceDate != evaluatedDate {
		c.Freshness = health.ReadinessFreshnessStale
		c.Confidence = health.ReadinessConfidenceProvisional
	} else {
		c.Freshness = health.ReadinessFreshnessOK
	}
	return c
}

func sleepQualityEvidence(date, sourceDate string, sleep, deep, awake *float64) health.ReadinessComponentEvidence {
	c := readinessComponent("sleep_quality", date, sourceDate, nil, 0, "")
	if sleep == nil || *sleep <= 0 {
		return c
	}
	if deep == nil || awake == nil {
		c.MissingReason = "missing_sleep_stage_details"
		return c
	}
	deepPct := 0.0
	if deep != nil {
		deepPct = *deep / *sleep * 100
	}
	value := deepPct
	c.Value = &value
	c.Present = true
	c.Freshness = health.ReadinessFreshnessOK
	c.Confidence = health.ReadinessConfidenceFinal
	c.MissingReason = ""
	return c
}

func sampleCount(r *dayRow, metric string) int {
	if r == nil {
		return 0
	}
	switch metric {
	case "hrv":
		return r.hrvN
	case "rhr":
		return r.rhrN
	case "resp":
		return r.respN
	case "spo2":
		return r.spo2N
	default:
		return 0
	}
}
