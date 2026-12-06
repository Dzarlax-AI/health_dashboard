package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// sensitiveMetricGroups name the catalog key groups that must stay on the
// server of the profile that owns them: cycle tracking, symptoms and mood (State
// of Mind), plus basal body temperature, which is cycle data. Evidence packets
// are built from typed, allow-listed structs, so these keys do not reach a
// provider today. The deny set below is the explicit backstop at the provider
// boundary. It matches exact catalog keys only, so ordinary prose or unrelated
// keys that merely share a prefix never block a generation.
var sensitiveMetricGroups = []string{
	"menstrual_", "intermenstrual_", "ovulation_", "symptom_", "mood_",
}

const basalBodyTemperatureKey = "basal_body_temperature"

var sensitiveMetricKeys = buildSensitiveMetricKeys()

func buildSensitiveMetricKeys() map[string]bool {
	keys := map[string]bool{basalBodyTemperatureKey: true}
	for key := range dbtmetrics.HealthKitLiveQuantities() {
		for _, prefix := range sensitiveMetricGroups {
			if strings.HasPrefix(key, prefix) {
				keys[key] = true
			}
		}
	}
	return keys
}

// ErrSensitiveMetricInPayload is returned when a provider payload names a metric
// that is never sent to an AI provider.
var ErrSensitiveMetricInPayload = errors.New("ai payload names a metric that is never sent to a provider")

// SensitiveMetricKey reports whether a metric key must never reach a provider.
func SensitiveMetricKey(key string) bool {
	return sensitiveMetricKeys[strings.ToLower(strings.TrimSpace(key))]
}

// RejectSensitiveMetrics fails when a JSON object key or a whole string value
// equals a sensitive metric key. Substrings and prefixes do not match.
func RejectSensitiveMetrics(payload []byte) error {
	if len(payload) == 0 {
		return nil
	}
	var decoded any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return rejectSensitiveText(string(payload))
	}
	return rejectSensitiveValue(decoded)
}

func rejectSensitiveValue(value any) error {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if err := rejectSensitiveText(key); err != nil {
				return err
			}
			if err := rejectSensitiveValue(item); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := rejectSensitiveValue(item); err != nil {
				return err
			}
		}
	case string:
		return rejectSensitiveText(v)
	}
	return nil
}

func rejectSensitiveText(text string) error {
	if SensitiveMetricKey(text) {
		return fmt.Errorf("%w: %s", ErrSensitiveMetricInPayload, strings.ToLower(strings.TrimSpace(text)))
	}
	return nil
}
