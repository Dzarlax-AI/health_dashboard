package health

func scoreRecovery(d RawMetrics, ls LangStrings) *BriefingSection {
	if len(d.HRV) == 0 && len(d.RHR) == 0 {
		return nil
	}
	sec := &BriefingSection{Key: "recovery", Title: ls["sec_recovery"], Icon: "battery"}
	score, maxScore := 0, 0

	if len(d.HRV) >= 9 {
		recent := avg(d.HRV[:7])
		baseline := avg(d.HRV[7:])
		pct := pctChange(recent, baseline)
		t := trend(pct, false)
		sd := stddev(d.HRV[7:])
		thresholdPct := 5.0
		if baseline > 0 && sd > 0 {
			thresholdPct = sd / baseline * 100
			if thresholdPct < 3 {
				thresholdPct = 3
			}
			if thresholdPct > 15 {
				thresholdPct = 15
			}
		}
		if pct > thresholdPct {
			score += 2
		} else if pct > -thresholdPct {
			score += 1
		}
		maxScore += 2
		note := ls["hrv_note_stable"]
		if pct > thresholdPct {
			note = ls["hrv_note_good"]
		} else if pct < -thresholdPct {
			note = ls["hrv_note_low"]
		}
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_hrv"], Value: fmtFloat(d.HRV[0], 0) + " ms", Note: note, Trend: t,
			AsOf: d.LatestDate("heart_rate_variability"),
		})
	}

	if len(d.RHR) >= 9 {
		recent := avg(d.RHR[:7])
		baseline := avg(d.RHR[7:])
		pct := pctChange(recent, baseline)
		t := trend(pct, true)
		if pct < -2 {
			score += 2
		} else if pct < 3 {
			score += 1
		}
		maxScore += 2
		note := ls["rhr_note_normal"]
		if pct < -3 {
			note = ls["rhr_note_low"]
		} else if pct > 5 {
			note = ls["rhr_note_high"]
		}
		sec.Details = append(sec.Details, BriefingDetail{
			Label: ls["lbl_resting_hr"], Value: fmtFloat(d.RHR[0], 0) + " bpm", Note: note, Trend: t,
			AsOf: d.LatestDate("resting_heart_rate"),
		})
	}

	if maxScore > 0 {
		ratio := float64(score) / float64(maxScore)
		if ratio >= 0.75 {
			sec.Status = "good"
			sec.Summary = ls["rec_summary_good"]
		} else if ratio >= 0.4 {
			sec.Status = "fair"
			sec.Summary = ls["rec_summary_fair"]
		} else {
			sec.Status = "low"
			sec.Summary = ls["rec_summary_low"]
		}
	}
	return sec
}

// The readiness score itself is computed by the readiness_score_v1 dbt macro;
// the constants below are the evidence thresholds the serving state reads.
const (
	// Minimum data points in baseline for meaningful z-score.
	minBaseline = 7

	MinSleepWindowHRVSamplesForFullConfidence = 4
	MinUnalignedHRVSamplesForProvisionalUse   = 3

	readinessFairCap = 65
	readinessLowCap  = 45
)

func readinessConfidenceRank(conf string) int {
	switch conf {
	case ReadinessConfidenceLow:
		return 2
	case ReadinessConfidenceProvisional:
		return 1
	default:
		return 0
	}
}

func readinessCapReasonRank(reason string) int {
	switch reason {
	case "illness_suspicion_high":
		return 4
	case "illness_suspicion_moderate":
		return 3
	case "no_components", "insufficient_components":
		return 3
	case "missing_same_day_evidence", "hrv_provisional", "hrv_sparse", "rhr_missing_overnight_hr_available":
		return 2
	case "sleep_quality_low", "stress_headline", "sleep_debt_headline":
		return 1
	default:
		return 0
	}
}

func updateReadinessServing(resp *BriefingResponse) {
	if resp == nil {
		return
	}
	resp.ReadinessServing = readinessServingState(resp.ReadinessConfidence, resp.ReadinessCapReason, resp.ReadinessComponents)
}

func readinessServingState(confidence, reason string, components []ReadinessComponentSummary) *ReadinessServingState {
	if confidence == "" {
		confidence = ReadinessConfidenceFinal
	}
	status := ReadinessServingFresh
	if len(components) == 0 && reason == "" {
		status = ReadinessServingMissing
	} else if reason == "missing_same_day_evidence" || reason == ReadinessStatusNoComponents || reason == ReadinessStatusInsufficientComponents {
		status = ReadinessServingMissing
	} else if hasComponentFreshness(components, ReadinessFreshnessStale) {
		status = ReadinessServingStale
	} else if reason == "hrv_provisional" || reason == "hrv_sparse" || reason == "rhr_missing_overnight_hr_available" ||
		readinessComponentsAccruing(components) || hasComponentFreshness(components, ReadinessFreshnessMissing) {
		// Formula 4 scores over the components present: a missing same-day
		// component no longer hides the score, it is data still arriving.
		// Data still arriving outranks a rule cap: an illness or sleep-debt cap
		// replaces the cap reason but must not hide accruing HRV or a missing RHR.
		status = ReadinessServingDataAccruing
	} else if reason == "sleep_quality_low" {
		status = ReadinessServingLowCoverage
	} else if reason != "" || confidence == ReadinessConfidenceProvisional {
		status = ReadinessServingCapped
	}
	copied := append([]ReadinessComponentSummary(nil), components...)
	return &ReadinessServingState{
		Status:     status,
		Confidence: confidence,
		Reason:     reason,
		Components: copied,
	}
}

// readinessComponentsAccruing reports a component whose evidence is still
// arriving: provisional confidence, or sleep-window HRV with too few samples
// for full confidence.
func readinessComponentsAccruing(components []ReadinessComponentSummary) bool {
	for _, c := range components {
		if !c.Present {
			continue
		}
		if c.Confidence == ReadinessConfidenceProvisional {
			return true
		}
		// A night HRV (formula 5) needs three samples, which is a normal night value, not a thin one.
		if c.Metric == "heart_rate_variability" && c.Window != ReadinessWindowNight && c.SampleCount > 0 && c.SampleCount < MinSleepWindowHRVSamplesForFullConfidence {
			return true
		}
	}
	return false
}

func hasComponentFreshness(components []ReadinessComponentSummary, freshness string) bool {
	for _, c := range components {
		switch c.Metric {
		case "heart_rate_variability", "resting_heart_rate", "sleep_total":
			if c.Freshness == freshness {
				return true
			}
		}
	}
	return false
}

func readinessComponentSummaries(e ReadinessEvidenceInput) []ReadinessComponentSummary {
	components := []ReadinessComponentEvidence{
		e.HRV,
		e.RHR,
		e.OvernightHR,
		e.SleepDuration,
		e.SleepQuality,
		e.Respiratory,
	}
	out := make([]ReadinessComponentSummary, 0, len(components))
	for _, c := range components {
		if c.Metric == "" {
			continue
		}
		out = append(out, ReadinessComponentSummary{
			Metric:        c.Metric,
			Present:       c.Present,
			Freshness:     c.Freshness,
			Confidence:    c.Confidence,
			SampleCount:   c.SampleCount,
			Value:         c.Value,
			MissingReason: c.MissingReason,
		})
	}
	return out
}

// ReadinessBand returns the stable band key (optimal / fair / low) for a
// 0-100 readiness score. The thresholds are defined once in SQL by
// experiments/dbt_metrics/macros/readiness_band_v1.sql; this Go mapping must
// stay identical to that macro (TestReadinessBandMacroMatchesGoForEveryScore
// checks every integer 0..100). Callers that need the localized label go
// through readinessLabelTip, which reads the band first and then looks up the
// matching i18n key.
//
// Exposed (capital R) so iOS and other JSON consumers receive the band
// in /api/dashboard / /api/health-briefing payloads and don't need to
// reimplement the threshold logic locally — issue #83 item #4 surfaced
// that iOS was hardcoding `>=70 Good, >=40 Fair, else Low`, which both
// drifts from the server's actual cutoffs (80 / 50) AND uses different
// English wording, producing dashboards that disagree with the briefing.
//
// Thresholds:
//   - optimal: score >= 80
//   - fair:    score >= 50
//   - low:     score <  50
func ReadinessBand(score int) string {
	if score >= 80 {
		return "optimal"
	}
	if score >= 50 {
		return "fair"
	}
	return "low"
}

// ReadinessLabel is the localized band word for a readiness score.
func ReadinessLabel(score int, ls LangStrings) string {
	label, _ := readinessLabelTip(score, ls)
	return label
}

func readinessLabelTip(score int, ls LangStrings) (label, tip string) {
	switch ReadinessBand(score) {
	case "optimal":
		return ls["readiness_optimal"], ls["tip_optimal"]
	case "fair":
		return ls["readiness_fair"], ls["tip_fair"]
	default:
		return ls["readiness_low"], ls["tip_low"]
	}
}
