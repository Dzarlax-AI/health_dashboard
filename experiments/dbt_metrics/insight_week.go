package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/insight_week_v1.sql
var insightWeek string

func InsightWeekSQL() string {
	return strings.NewReplacer("{{ today }}", "$1::text::date", "{{ observations }}", "$2::jsonb").Replace(macroBody(insightWeek))
}
