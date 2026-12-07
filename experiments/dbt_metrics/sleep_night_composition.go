package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/sleep_night_composition_v1.sql
var sleepNightCompositionMacro string

// SleepNightCompositionSQL renders the per-night stage composition and
// coverage used by /api/sleep/nights. inputs must expose total, awake, deep,
// rem, core and unspecified (hours); every other input column passes through.
func SleepNightCompositionSQL(inputs string) string {
	body := macroBody(stripJinjaComments(sleepNightCompositionMacro))
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}

// stripJinjaComments removes {# ... #} blocks, which dbt drops at render time
// but PostgreSQL would reject.
func stripJinjaComments(s string) string {
	for {
		start := strings.Index(s, "{#")
		if start < 0 {
			return s
		}
		end := strings.Index(s[start:], "#}")
		if end < 0 {
			panic("unterminated jinja comment in embedded dbt macro")
		}
		s = s[:start] + s[start+end+2:]
	}
}
