package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// sensitiveMetricPrefixes name health data that must stay on the server of the
// profile that owns it: cycle tracking, symptoms and mood (State of Mind), plus
// basal body temperature, which is cycle data. Evidence packets are built from
// typed, allow-listed structs, so these keys do not reach a provider today.
// This list is the explicit backstop: the provider boundary refuses a payload
// that mentions one, so a future packet change cannot leak them.
var sensitiveMetricPrefixes = []string{
	"menstrual_", "intermenstrual_", "ovulation_", "symptom_", "mood_", "basal_body_temperature",
}

// ErrSensitiveMetricInPayload is returned when a provider payload names a metric
// that is never sent to an AI provider.
var ErrSensitiveMetricInPayload = errors.New("ai payload names a metric that is never sent to a provider")

// SensitiveMetricKey reports whether a metric key must never reach a provider.
func SensitiveMetricKey(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	for _, prefix := range sensitiveMetricPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

var metricTokenPattern = regexp.MustCompile(`[A-Za-z0-9_]+`)

// RejectSensitiveMetrics scans every object key and string value of a JSON
// payload for sensitive metric keys. A token such as "fact:symptom_headache" or
// "metrics.mood_valence" is caught because tokens split on punctuation. Payloads
// that are not JSON are scanned as text.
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
	for _, token := range metricTokenPattern.FindAllString(text, -1) {
		if SensitiveMetricKey(token) {
			return fmt.Errorf("%w: %s", ErrSensitiveMetricInPayload, strings.ToLower(token))
		}
	}
	return nil
}
