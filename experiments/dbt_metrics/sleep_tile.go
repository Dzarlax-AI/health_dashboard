package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/sleep_tile_v1.sql
var sleepTileMacro string

// SleepTileSQL renders the sleep tile selection (inputs expose score_pct, confidence, score_date, night_hours, night_date).
func SleepTileSQL(inputs string) string {
	body := macroBody(stripJinjaComments(sleepTileMacro))
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}
