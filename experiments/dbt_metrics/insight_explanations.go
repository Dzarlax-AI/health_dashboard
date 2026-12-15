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

var InsightSleepStagesSQL = strings.NewReplacer(
	"{{ params }}", `select $1::text as day,$2::text as fingerprint,$3::jsonb as episode`,
	"{{ nights }}", `select * from completed_night_sleep where wake_date between $4 and $1`,
	"{{ segments }}", `select s.*,n.source,to_char((ts at time zone $5::text)+interval '12 hours','YYYY-MM-DD') as local_day
 from unnest($6::text[],$7::timestamptz[],$8::float8[]) as s(metric,ts,hours) join completed_night_sleep n on n.wake_date=$1 and n.input_hash=$2`,
).Replace(macroBody(insightSleepStages))
