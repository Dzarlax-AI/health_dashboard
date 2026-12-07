// Command runtimefields audits catalog DTO paths and queries synthetic production calculations.
// Only values returned by production calculations are emitted.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

type row struct {
	MetricID string            `json:"metric_id"`
	Key      map[string]string `json:"key"`
	Profile  string            `json:"profile"`
	Value    any               `json:"value"`
	Status   string            `json:"status"`
	Version  *string           `json:"version"`
	Source   string            `json:"source,omitempty"`
}

func main() {
	id := flag.String("metric", "", "metric ID (default: all)")
	flag.Parse()
	// The twin-derived values (briefing, sleep balance, canonical night, sleep
	// quality) were produced once by the former Go calculators on synthetic
	// inputs and are committed as a golden fixture; the dbt macros are the only
	// formula source now. The remaining captures run live production code.
	var golden struct {
		Balance  health.SleepDurationBalance
		Night    health.CompletedNightSleep
		Quality  *health.SleepQualityBreakdown
		Briefing *health.BriefingResponse
		Raw      health.RawMetrics
	}
	body, err := os.ReadFile(filepath.Join(goldenfix.Dir(), "runtimefields_captures.json"))
	must(err)
	must(json.Unmarshal(body, &golden))
	balance, night, quality, brief, raw := golden.Balance, golden.Night, golden.Quality, golden.Briefing, golden.Raw
	brief.RawMetrics = &raw
	// The live signals come from the illness_*_v1 macros; this literal is the
	// signature-flag signal they emit for StressFlags=[illness_signature].
	illness := &health.IllnessSuspicion{Date: "2026-10-26", Signals: []health.IllnessEvidenceSignal{{
		Metric: "stress_flags", Kind: "stress_flag", Role: "context", Category: "stress_flag", Direction: "present",
		Strength: "mild", Status: "ok", Contributes: true, Method: "stress_flags",
		Evidence: "Existing stress flag present: illness_signature.",
	}}}
	if len(balance.Periods) == 0 {
		panic("expected balance periods")
	}
	if brief.Sleep == nil || brief.EnergyBank == nil || len(brief.MetricCards) == 0 {
		panic(fmt.Sprintf("briefing sleep=%v energy=%v cards=%d score=%d", brief.Sleep != nil, brief.EnergyBank != nil, len(brief.MetricCards), brief.ReadinessScore))
	}
	morning := health.SelectMorningReportSleep("2026-10-26", []health.CompletedNightSleep{night})
	bands := health.DefaultV2VerdictBands()
	snapshot := health.BuildDailyInsightSnapshot(brief, "en")

	decision := health.BuildDailyDecision(brief)
	type capture struct {
		value   any
		source  string
		version *string
		key     map[string]string
	}
	dayKey := func(day string) map[string]string { return map[string]string{"date": day} }
	mainVersion := night.AlgorithmVersion
	captures := map[string]capture{
		"sleep_summary":     {brief.Sleep, "golden:ComputeBriefing", nil, dayKey(raw.LastDate)},
		"energy_bank":       {brief.EnergyBank, "golden:ComputeBriefing", nil, dayKey(raw.LastDate)},
		"trend_card":        {brief.MetricCards[0], "golden:ComputeBriefing", nil, map[string]string{"date": raw.LastDate, "metric": brief.MetricCards[0].Metric}},
		"illness_evidence":  {illness.Signals[0], "health.ComputeIllnessSuspicion", nil, map[string]string{"date": illness.Date, "metric": illness.Signals[0].Metric, "kind": illness.Signals[0].Kind}},
		"sleep_balance_day": {balance.Periods[0], "golden:CalculateSleepDurationBalance", nil, map[string]string{"wake_date": balance.WakeDate, "period_wake_date": balance.Periods[0].WakeDate}},
		"verdict_bands":     {bands, "health.DefaultV2VerdictBands", nil, map[string]string{"kind": "default_v2"}},
		"main_night":        {night, "golden:CanonicalizeCompletedNight", &mainVersion, map[string]string{"wake_date": night.WakeDate}},
		"morning_sleep":     {morning, "health.SelectMorningReportSleep", nil, map[string]string{"report_date": morning.ReportDate, "wake_date": morning.Date}},
		"sleep_quality":     {quality, "golden:ComputeSleepQualityBreakdown", nil, map[string]string{"wake_date": night.WakeDate}},
		"sleep_balance":     {balance, "golden:CalculateSleepDurationBalance", nil, map[string]string{"wake_date": balance.WakeDate}},
		"today_decision":    {decision, "health.BuildDailyDecision", nil, map[string]string{"date": raw.LastDate, "decision_id": decision.ID}},
		"readiness":         {brief, "golden:ComputeBriefing", nil, dayKey(raw.LastDate)},
	}
	if snapshot != nil && len(snapshot.Evidence) > 0 {
		version := snapshot.Version
		captures["today_evidence"] = capture{snapshot.Evidence[0], "health.BuildDailyInsightSnapshot", &version, map[string]string{"date": snapshot.Date, "evidence_id": snapshot.Evidence[0].ID}}
	}
	rows := []row{}
	for family, capture := range captures {
		values, err := dbtmetrics.ProjectFamilyValues(family, capture.value)
		must(err)
		for metric, value := range values {
			if *id != "" && *id != metric {
				continue
			}
			rows = append(rows, row{MetricID: metric, Key: capture.key, Profile: "synthetic", Value: value, Status: "captured", Version: capture.version, Source: capture.source})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].MetricID < rows[j].MetricID })
	found := len(rows) > 0
	if !found {
		fmt.Fprintln(os.Stderr, "unknown metric:", *id)
		os.Exit(2)
	}
	body, err = json.MarshalIndent(rows, "", "  ")
	must(err)
	body = append(body, '\n')
	if dir := os.Getenv("HEALTH_METRIC_AUDIT_DIR"); dir != "" {
		must(os.MkdirAll(dir, 0700))
		must(os.WriteFile(filepath.Join(dir, "runtimefields.json"), body, 0600))
	} else {
		_, err = os.Stdout.Write(body)
		must(err)
	}
}
func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
