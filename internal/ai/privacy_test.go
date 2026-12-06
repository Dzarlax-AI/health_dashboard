package ai

import (
	"context"
	"errors"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

func TestSensitiveMetricKeys(t *testing.T) {
	for _, key := range []string{
		"menstrual_flow", "menstrual_cycle_start", "intermenstrual_bleeding", "ovulation_test_result",
		"symptom_headache", "symptom_mood_changes", "mood_valence", "mood_valence_daily",
		"basal_body_temperature", "Symptom_Fever",
	} {
		if !SensitiveMetricKey(key) {
			t.Errorf("%s must be sensitive", key)
		}
	}
	for _, key := range []string{"heart_rate", "wrist_temperature", "body_temperature", "sleep_total", "mindful_minutes", "readiness"} {
		if SensitiveMetricKey(key) {
			t.Errorf("%s must not be sensitive", key)
		}
	}
}

// Every live key the catalog could add for cycle, symptom or mood data is
// covered by the deny list, so a new catalog entry cannot bypass it.
func TestEveryCatalogCycleSymptomAndMoodKeyIsDenied(t *testing.T) {
	seen := 0
	for key := range dbtmetrics.HealthKitLiveQuantities() {
		sensitive := false
		for _, prefix := range []string{"menstrual_", "intermenstrual_", "ovulation_", "symptom_", "mood_"} {
			if len(key) >= len(prefix) && key[:len(prefix)] == prefix {
				sensitive = true
			}
		}
		if key == "basal_body_temperature" {
			sensitive = true
		}
		if sensitive {
			seen++
			if !SensitiveMetricKey(key) {
				t.Errorf("%s is not denied", key)
			}
		}
	}
	if seen < 40 {
		t.Fatalf("only %d sensitive catalog keys found", seen)
	}
}

func TestRejectSensitiveMetricsMatchesExactKeys(t *testing.T) {
	for name, payload := range map[string]string{
		"object key":     `{"metrics":{"symptom_headache":2}}`,
		"string value":   `{"facts":[{"id":"mood_valence","value":0.2}]}`,
		"nested":         `{"a":{"b":[{"metric":"menstrual_flow"}]}}`,
		"uppercase":      `{"k":"MOOD_VALENCE_DAILY"}`,
		"basal":          `{"k":"basal_body_temperature"}`,
		"intermenstrual": `{"k":"intermenstrual_bleeding"}`,
	} {
		if err := RejectSensitiveMetrics([]byte(payload)); !errors.Is(err, ErrSensitiveMetricInPayload) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for key := range sensitiveMetricKeys {
		if err := RejectSensitiveMetrics([]byte(`{"x":["` + key + `"]}`)); !errors.Is(err, ErrSensitiveMetricInPayload) {
			t.Errorf("%s was not rejected: %v", key, err)
		}
	}
}

func TestRejectSensitiveMetricsLeavesOrdinaryPayloadsAlone(t *testing.T) {
	for name, payload := range map[string]string{
		"empty":           ``,
		"ordinary facts":  `{"facts":[{"id":"resting_heart_rate","value":52},{"id":"wrist_temperature","value":0.1}],"date":"2026-11-01"}`,
		"sleep":           `{"night_sleep":{"recorded_sleep_minutes":420}}`,
		"sentence":        `{"text":"Your mood and symptoms are not part of this report; symptom_ and mood_ words are fine"}`,
		"unlisted prefix": `{"mood_check":"ok","symptom_note":"fatigue","fact":"mood_check","x":"fact:symptom_headache"}`,
		"plain text":      `symptom_fever reported`,
	} {
		if err := RejectSensitiveMetrics([]byte(payload)); err != nil {
			t.Errorf("%s: unexpected error %v", name, err)
		}
	}
}

// Both adapters reject a sensitive payload before any network call, even with
// no API key configured, so the guard cannot be skipped by a later refactor.
func TestProvidersRefuseSensitivePayloadsBeforeSending(t *testing.T) {
	request := GenerationRequest{Prompt: "p", UserPayload: []byte(`{"facts":[{"id":"symptom_fatigue"}]}`), Language: "en"}
	for _, id := range []string{ProviderGemini, ProviderOpenAI} {
		provider, err := GetProvider(id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = provider.Generate(context.Background(), ProviderConfig{APIKey: "unused", Model: "m"}, request)
		if !errors.Is(err, ErrSensitiveMetricInPayload) {
			t.Errorf("%s: err = %v", id, err)
		}
	}
}

func TestRejectSensitiveMetricsCannotBeBypassedByDuplicateNamesOrOverflow(t *testing.T) {
	for name, payload := range map[string]string{
		"duplicate name, sensitive first": `{"symptom_headache":1,"symptom_headache":2}`,
		"duplicate name hides a value":    `{"id":"mood_valence","id":"resting_heart_rate"}`,
		"duplicate parent":                `{"a":{"menstrual_flow":1},"a":{}}`,
		"numeric overflow":                `{"value":1e999999,"id":"ovulation_test_result"}`,
		"huge integer":                    `{"n":123456789012345678901234567890,"k":"symptom_fever"}`,
		"truncated":                       `{"id":"mood_valence","x":`,
		"trailing garbage":                `{"id":"resting_heart_rate"} {`,
		"invalid after a clean prefix":    `[{"a":"b"},}`,
		"quoted scalar":                   `"basal_body_temperature"`,
	} {
		if err := RejectSensitiveMetrics([]byte(payload)); !errors.Is(err, ErrSensitiveMetricInPayload) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for name, payload := range map[string]string{
		"large ordinary numbers": `{"value":1e300,"n":123456789012345678901234567890,"id":"resting_heart_rate"}`,
		"duplicate ordinary":     `{"id":"a","id":"b"}`,
		"plain text":             `heart rate summary`,
	} {
		if err := RejectSensitiveMetrics([]byte(payload)); err != nil {
			t.Errorf("%s: unexpected error %v", name, err)
		}
	}
}
