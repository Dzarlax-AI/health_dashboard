package health

import "testing"

func TestApplyIllnessSafetyCap_UpdatesMetadataAtBoundary(t *testing.T) {
	resp := &BriefingResponse{
		ReadinessScore:        readinessFairCap,
		ReadinessDisplayScore: readinessFairCap,
		ReadinessRawScore:     readinessFairCap,
		ReadinessConfidence:   ReadinessConfidenceFinal,
		ReadinessBand:         ReadinessBand(readinessFairCap),
		RecoveryPct:           readinessFairCap,
		IllnessSuspicion:      &IllnessSuspicion{Confidence: IllnessConfidenceModerate},
	}

	ApplyIllnessSafetyCap(resp, GetStrings("en"))

	if resp.ReadinessDisplayScore != readinessFairCap {
		t.Fatalf("display score = %d, want %d", resp.ReadinessDisplayScore, readinessFairCap)
	}
	if resp.ReadinessConfidence != ReadinessConfidenceProvisional {
		t.Fatalf("confidence = %q", resp.ReadinessConfidence)
	}
	if resp.ReadinessCapReason != "illness_suspicion_moderate" {
		t.Fatalf("cap reason = %q", resp.ReadinessCapReason)
	}
	if resp.ReadinessServing == nil || resp.ReadinessServing.Status != ReadinessServingCapped {
		t.Fatalf("serving = %+v, want capped", resp.ReadinessServing)
	}
}

func TestApplyIllnessSafetyCap_HighIllnessReasonWinsOverSleepQuality(t *testing.T) {
	resp := &BriefingResponse{
		ReadinessScore:        readinessLowCap,
		ReadinessDisplayScore: readinessLowCap,
		ReadinessRawScore:     70,
		ReadinessConfidence:   ReadinessConfidenceLow,
		ReadinessCapReason:    "sleep_quality_low",
		ReadinessBand:         ReadinessBand(readinessLowCap),
		RecoveryPct:           readinessLowCap,
		IllnessSuspicion:      &IllnessSuspicion{Confidence: IllnessConfidenceHigh},
	}

	ApplyIllnessSafetyCap(resp, GetStrings("en"))

	if resp.ReadinessDisplayScore != readinessLowCap {
		t.Fatalf("display score = %d, want %d", resp.ReadinessDisplayScore, readinessLowCap)
	}
	if resp.ReadinessCapReason != "illness_suspicion_high" {
		t.Fatalf("cap reason = %q", resp.ReadinessCapReason)
	}
}

func TestReadinessServingState_MissingCoreComponentWins(t *testing.T) {
	state := readinessServingState(ReadinessConfidenceProvisional, "missing_same_day_evidence", []ReadinessComponentSummary{
		{Metric: "heart_rate_variability", Present: true, Freshness: ReadinessFreshnessOK, Confidence: ReadinessConfidenceFinal},
		{Metric: "resting_heart_rate", Present: false, Freshness: ReadinessFreshnessMissing, Confidence: ReadinessConfidenceFinal, MissingReason: "missing_same_day_value"},
		{Metric: "sleep_total", Present: true, Freshness: ReadinessFreshnessOK, Confidence: ReadinessConfidenceFinal},
	})
	if state.Status != ReadinessServingMissing {
		t.Fatalf("status = %q, want missing", state.Status)
	}
	if state.Confidence != ReadinessConfidenceProvisional || state.Reason != "missing_same_day_evidence" {
		t.Fatalf("state = %+v, want provisional missing_same_day_evidence", state)
	}
}

func TestReadinessServingState_EvidenceFreeInputIsMissing(t *testing.T) {
	state := readinessServingState(ReadinessConfidenceFinal, "", nil)
	if state.Status != ReadinessServingMissing {
		t.Fatalf("status = %q, want missing", state.Status)
	}
	if state.Confidence != ReadinessConfidenceFinal {
		t.Fatalf("confidence = %q, want final", state.Confidence)
	}
}

func presentReadinessComponent(metric string, value float64, samples int) ReadinessComponentEvidence {
	return ReadinessComponentEvidence{
		Metric:        metric,
		Value:         &value,
		Present:       true,
		EvaluatedDate: "2026-06-04",
		SourceDate:    "2026-06-04",
		Freshness:     ReadinessFreshnessOK,
		SampleCount:   samples,
		Confidence:    ReadinessConfidenceFinal,
	}
}

func missingReadinessComponent(metric string) ReadinessComponentEvidence {
	return ReadinessComponentEvidence{
		Metric:        metric,
		EvaluatedDate: "2026-06-04",
		Freshness:     ReadinessFreshnessMissing,
		Confidence:    ReadinessConfidenceLow,
		MissingReason: "missing_same_day_value",
	}
}

func TestReadinessServingStateAccruingOutranksCap(t *testing.T) {
	ok := func(metric string) ReadinessComponentSummary {
		return ReadinessComponentSummary{Metric: metric, Present: true, Freshness: ReadinessFreshnessOK, Confidence: ReadinessConfidenceFinal, SampleCount: 6}
	}
	sparseHRV := ok("heart_rate_variability")
	sparseHRV.SampleCount = 2
	provisionalHRV := ok("heart_rate_variability")
	provisionalHRV.Confidence = ReadinessConfidenceProvisional
	for name, tc := range map[string]struct {
		confidence, reason string
		components         []ReadinessComponentSummary
		want               string
	}{
		"sleep debt cap with complete data":  {ReadinessConfidenceProvisional, "sleep_debt_headline", []ReadinessComponentSummary{ok("heart_rate_variability"), ok("resting_heart_rate")}, ReadinessServingCapped},
		"illness cap hides sparse HRV":       {ReadinessConfidenceLow, "illness_suspicion_high", []ReadinessComponentSummary{sparseHRV, ok("resting_heart_rate")}, ReadinessServingDataAccruing},
		"illness cap hides provisional HRV":  {ReadinessConfidenceProvisional, "illness_suspicion_moderate", []ReadinessComponentSummary{provisionalHRV, ok("resting_heart_rate")}, ReadinessServingDataAccruing},
		"RHR not yet computed, overnight HR": {ReadinessConfidenceProvisional, "rhr_missing_overnight_hr_available", []ReadinessComponentSummary{ok("heart_rate_variability"), ok("heart_rate")}, ReadinessServingDataAccruing},
		"complete data, no cap":              {ReadinessConfidenceFinal, "", []ReadinessComponentSummary{ok("heart_rate_variability"), ok("resting_heart_rate")}, ReadinessServingFresh},
	} {
		if got := readinessServingState(tc.confidence, tc.reason, tc.components).Status; got != tc.want {
			t.Errorf("%s: status %q, want %q", name, got, tc.want)
		}
	}
}
