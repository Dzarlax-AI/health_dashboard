package ai

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

// The provider never sees more precision than the reader: whole steps,
// whole beats, minutes instead of decimal hours, and no debug notes or
// bookkeeping flags.
func TestMorningPayloadHasNoRawFloatsOrDebugNotes(t *testing.T) {
	sleep, deep, hrv, rhr, steps, spo2, temp := 7.1666667, 1.2333333, 47.83, 58.4, 8234.6, 96.71, -0.327
	partial, base, recent := 5.4166667, 7.35, 7.0833333
	activitySteps := 9123.7
	evidence := health.MorningInsightEvidence{
		Date: "2026-11-09",
		Daily: []health.DailyHealthMetrics{{Date: "2026-11-09", Sleep: &sleep, Deep: &deep, HRV: &hrv, RHR: &rhr,
			Steps: &steps, SpO2: &spo2, WristTemp: &temp}},
		EnergyBank: &health.EnergyBank{Current: 51, Capacity: 91, HRVZRaw: 1.234567,
			Components:  []health.EnergyBankComponent{{Name: "autonomic_stress", Value: 12, Note: "HRV 48ms (+1.2 SD) vs 28d"}},
			Flags:       []string{"data_accruing", "recovering"},
			FlagDetails: []health.FlagDetail{{Key: "data_accruing", Label: "Day in progress"}, {Key: "recovering", Label: "Recovering"}}},
		NightSleep: &health.MorningReportSleep{ReportDate: "2026-11-09", Date: "2026-11-09", Hours: &partial,
			BaselineHours: &base, RecentRecordedMeanHours: &recent, Capture: health.NightCapturePartial,
			Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional,
			YesterdayActivity: &health.MorningYesterdayActivity{Date: "2026-11-08", Steps: &activitySteps},
			Observed:          &health.MorningSleepReadiness{Hours: 2.75, Episode: &health.MorningSleepEpisode{AsleepMinutes: 165}}},
	}
	encoded, err := MorningProviderPayload(evidence)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	if m := regexp.MustCompile(`\d+\.\d{2,}`).FindString(text); m != "" {
		t.Fatalf("raw float %s reached the provider: %s", m, text)
	}
	for _, leaked := range []string{"hrv_z_raw", "SD", "data_accruing", "Day in progress", `"note"`, `"hours"`, `"baseline_hours"`, `"recent_recorded_mean_hours"`} {
		if strings.Contains(text, leaked) {
			t.Fatalf("payload leaks %q: %s", leaked, text)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatal(err)
	}
	day := payload["daily"].([]any)[0].(map[string]any)
	for key, want := range map[string]float64{"sleep_minutes": 430, "deep_minutes": 74, "hrv": 48, "rhr": 58, "steps": 8235, "spo2": 97, "wrist_temp": -0.3} {
		if day[key] != want {
			t.Errorf("daily %s = %v, want %v", key, day[key], want)
		}
	}
	night := payload["night_sleep"].(map[string]any)
	if night["recorded_sleep_minutes"] != float64(325) || night["prior_comparable_mean_minutes"] != float64(441) || night["recent_recorded_mean_minutes"] != float64(425) {
		t.Fatalf("night minutes = %v", night)
	}
	if got := night["yesterday_activity"].(map[string]any)["steps"]; got != float64(9124) {
		t.Fatalf("yesterday steps = %v", got)
	}
	observed := night["observed"].(map[string]any)
	if _, ok := observed["hours"]; ok {
		t.Fatalf("observed decimal hours survived next to the episode minutes: %v", observed)
	}
	if got := observed["episode"].(map[string]any)["asleep_minutes"]; got != float64(165) {
		t.Fatalf("observed episode minutes = %v", got)
	}
	// Without an observed episode the duration survives as whole minutes.
	evidence.NightSleep.Observed = &health.MorningSleepReadiness{Hours: 2.75}
	withoutEpisode, err := MorningProviderPayload(evidence)
	if err != nil {
		t.Fatal(err)
	}
	var second map[string]any
	if err := json.Unmarshal(withoutEpisode, &second); err != nil {
		t.Fatal(err)
	}
	observedOnly := second["night_sleep"].(map[string]any)["observed"].(map[string]any)
	if _, ok := observedOnly["hours"]; ok || observedOnly["recorded_sleep_minutes"] != float64(165) {
		t.Fatalf("observed without episode = %v, want 165 whole minutes", observedOnly)
	}
	bank := payload["energy_bank"].(map[string]any)
	if flags := bank["flags"].([]any); len(flags) != 1 || flags[0] != "recovering" {
		t.Fatalf("flags = %v", flags)
	}
}
