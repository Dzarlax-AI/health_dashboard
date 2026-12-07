package storage

import (
	"encoding/json"

	"health-receiver/internal/health"
)

// Capture only the measured fields consumed by the catalog and replay models.
// computeBriefing has already applied both the headline and final illness caps.
// The solver's earlier receipt retains its original evidence and cutoff.
func todayBriefingCapture(b *health.BriefingResponse) (json.RawMessage, json.RawMessage, error) {
	d := b.RawMetrics
	if d == nil {
		return nil, nil, nil
	}
	headline, illness := "", ""
	decision := map[string]any{}
	if b.Headline != nil {
		headline = b.Headline.Key
	}
	if b.IllnessSuspicion != nil {
		illness = b.IllnessSuspicion.Confidence
		decision["illness_suspicion"] = map[string]any{"signals": b.IllnessSuspicion.Signals}
	}
	if b.Sleep != nil {
		decision["sleep"] = map[string]any{"latest_total": b.Sleep.LatestTotal}
	}
	if b.EnergyBank != nil {
		decision["energy_bank"] = map[string]any{"flags": b.EnergyBank.Flags}
	}
	packet := map[string]any{"reader": "morning", "effective": morningReadinessInput(d),
		"headline": headline, "final_illness": illness,
		"raw": map[string]any{"ReadinessEvidence": d.ReadinessEvidence}, "decision": decision,
		// v2: calendar-aligned nights (index 0 = LastDate, null = no data).
		// v1 receipts carried per-metric compacted arrays and are not replayed.
		"weekly_inputs_v2": weeklyCaptureInputs(*d),
	}
	metric, sleep := d.SleepCardSeries()
	// The live selector returns at most 30 observations. A larger future input
	// needs a new capture version so its full baseline can be reproduced.
	if max(len(d.Steps), len(d.RHR), len(d.HRV), len(d.Resp), len(sleep)) <= 30 {
		trends := map[string]any{"Steps": d.Steps, "RHR": d.RHR, "HRV": d.HRV, "Resp": d.Resp}
		if metric == "night_sleep_total" {
			trends["NightSleep"] = sleep
		} else {
			trends["Sleep"] = sleep
		}
		packet["trend_inputs_v1"] = trends
	}
	if max(len(d.Steps), len(d.Cal), len(d.Exercise), len(d.SpO2), len(d.VO2), len(d.Resp)) <= 30 {
		packet["section_inputs_v1"] = briefingSectionInputs(d)
	}
	inputs, err := json.Marshal(packet)
	if err != nil {
		return nil, nil, err
	}
	observed, err := json.Marshal(map[string]any{"raw_score": b.ReadinessRawScore, "display_score": b.ReadinessDisplayScore,
		"score": b.ReadinessScore, "today": b.ReadinessToday, "recovery_pct": b.RecoveryPct, "recovery_source": b.RecoverySource,
		"band": b.ReadinessBand, "today_band": b.ReadinessTodayBand, "confidence": b.ReadinessConfidence, "cap_reason": b.ReadinessCapReason,
		"quality": b.SleepQuality})
	if err != nil {
		return nil, nil, err
	}
	return json.RawMessage(inputs), json.RawMessage(observed), nil
}

func weeklyCaptureInputs(d health.RawMetrics) map[string]any {
	sleep, deep, rem, awake := health.WeeklySleepInputs(d)
	return map[string]any{"Sleep": sleep, "Deep": deep, "REM": rem, "Awake": awake}
}

// briefingSectionInputs is the receipt's section_inputs_v1: the six series the
// catalog replay scores. It is deliberately not the serving input
// (health.SectionInputs), so captured receipts keep their content.
func briefingSectionInputs(d *health.RawMetrics) map[string]any {
	return map[string]any{"Steps": d.Steps, "Cal": d.Cal, "Exercise": d.Exercise, "SpO2": d.SpO2, "VO2": d.VO2, "Resp": d.Resp}
}
