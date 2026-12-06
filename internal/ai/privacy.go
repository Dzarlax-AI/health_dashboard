package ai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
//
// JSON is read token by token, so a duplicate object name (which a map decode
// would collapse to its last value) and a number that overflows float64 cannot
// hide a key. Bytes that look like JSON (start with { [ or ") but cannot be
// fully tokenized are rejected. Other input is treated as plain text.
func RejectSensitiveMetrics(payload []byte) error {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '{' && trimmed[0] != '[' && trimmed[0] != '"' {
		return rejectSensitiveText(string(payload))
	}
	unreadable := fmt.Errorf("%w: payload is not fully readable JSON", ErrSensitiveMetricInPayload)
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	depth, values := 0, 0
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			if depth != 0 || values != 1 {
				return unreadable // truncated, or more than one top-level value
			}
			return nil
		}
		if err != nil {
			return unreadable
		}
		switch t := token.(type) {
		case json.Delim:
			if t == '{' || t == '[' {
				if depth == 0 {
					values++
				}
				depth++
			} else {
				depth--
			}
		case string:
			if depth == 0 {
				values++
			}
			if err := rejectSensitiveText(t); err != nil {
				return err
			}
		default:
			if depth == 0 {
				values++
			}
		}
	}
}

func rejectSensitiveText(text string) error {
	if SensitiveMetricKey(text) {
		return fmt.Errorf("%w: %s", ErrSensitiveMetricInPayload, strings.ToLower(strings.TrimSpace(text)))
	}
	return nil
}
