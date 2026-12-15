package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/insight_story_v1.sql
var story string
var InsightStorySQL = strings.ReplaceAll(macroBody(story), "{{ inputs }}", "select $1::jsonb as payload")
