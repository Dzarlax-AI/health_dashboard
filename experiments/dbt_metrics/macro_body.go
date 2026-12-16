package dbtmetrics

import (
	_ "embed"
	"strconv"
	"strings"

	"health-receiver/internal/sleepbounds"
)

//go:embed macros/insight_energy_events.sql
var insightEnergyEvents string

// Runtime adapters use single-macro files with a one-line declaration.
func macroBody(macro string) string {
	header, body, found := strings.Cut(strings.TrimSpace(macro), "\n")
	body, closed := strings.CutSuffix(strings.TrimSpace(body), "{% endmacro %}")
	if !found || !closed || !strings.HasPrefix(header, "{% macro ") || !strings.HasSuffix(header, "%}") {
		panic("invalid embedded dbt macro declaration")
	}
	const events = "{{ insight_energy_events() }}"
	if strings.Contains(body, events) {
		body = strings.ReplaceAll(body, events, macroBody(insightEnergyEvents))
	}
	// Shared zero-argument macros are resolved here, from the same Go
	// constant the dbt macro mirrors; see sleep_plausible_min_hours.sql.
	body = strings.ReplaceAll(body, "{{ sleep_plausible_min_hours() }}",
		strconv.FormatFloat(sleepbounds.PlausibleMinHours, 'f', 1, 64))
	// The hrv_drop threshold of stress formula 3 (the macro default).
	body = strings.ReplaceAll(body, "{{ hrv_drop_threshold }}", "2.0")
	// The load scale of stress formula 4 (the macro default: a 15-hour day).
	body = strings.ReplaceAll(body, "{{ load_hours }}", "15.0")
	return strings.TrimSpace(expandDeviceKind(body))
}
