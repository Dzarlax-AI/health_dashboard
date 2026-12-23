package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/insight_sleep_stages.sql
var insightSleepStages string

//go:embed macros/insight_score_factors.sql
var insightScoreFactors string

var InsightScoreFactorsSQL = strings.ReplaceAll(macroBody(insightScoreFactors), "{{ inputs }}",
	`select $1::jsonb as quality,$2::jsonb as recovery,$3::int as morning,$4::int as drain,
          $5::int as bank,$6::int as restored,$7::text[] as flags`)

// InsightSleepStagesSQL renders the sleep phases of the night $1 with the identity $2.
// nights is a relation of canonical nights from $4 to $1; the caller reads the
// segments of the same nights.
func InsightSleepStagesSQL(nights string) string {
	return strings.NewReplacer(
		"{{ params }}", `select $1::text as day,$2::text as fingerprint,$3::jsonb as episode`,
		"{{ nights }}", `select * from `+nights+` as stored_nights`,
		"{{ segments }}", `select s.*,n.source,to_char((ts at time zone $5::text)+interval '12 hours','YYYY-MM-DD') as local_day
 from unnest($6::text[],$7::timestamptz[],$8::float8[]) as s(metric,ts,hours) join nights n on n.wake_date=$1 and n.input_hash=$2`,
	).Replace(macroBody(insightSleepStages))
}
