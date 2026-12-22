package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed models/hrv_receipt_points_v1.sql
var hrvReceiptPointsModel string

//go:embed models/semantic_hrv_observation_v1.sql
var semanticHRVObservationModel string

const (
	hrvReceiptMetricPointsRef = `{{ source('source_data','metric_points') }}`
	hrvReceiptHealthRecords   = `{{ source('source_data','health_records') }}`
	hrvObservationInputRef    = `{{ ref('hrv_receipt_points_v1') if var('hrv_receipt_inputs', false) or var('tenant_native_catalog', false) else source('source_data','hrv_point') }}`
)

// modelBody drops the (possibly multi-line) config() call that opens a dbt model file.
func modelBody(model string) string {
	model = strings.TrimSpace(model)
	if !strings.HasPrefix(model, "{{ config(") {
		panic("embedded dbt model has no config call")
	}
	end := strings.Index(model, ") }}")
	if end < 0 {
		panic("embedded dbt model has an unterminated config call")
	}
	return strings.TrimSpace(model[end+len(") }}"):])
}

// ReadinessHRVObservationSQL renders semantic_hrv_observation_v1 (on hrv_receipt_points_v1) over the
// tenant tables for the Go reader: the same HRV eligibility rules as the dbt model, with the HRV
// points limited to the date texts between fromParam and toParam (inclusive, 'YYYY-MM-DD', SQL
// expressions). It is a select statement; wrap it in parentheses to use it as a relation.
func ReadinessHRVObservationSQL(fromParam, toParam string) string {
	return readinessHRVObservations(readinessHRVReceiptPoints(fromParam, toParam))
}

func readinessHRVReceiptPoints(fromParam, toParam string) string {
	receipt := modelBody(hrvReceiptPointsModel)
	receipt = strings.Replace(receipt, hrvReceiptMetricPointsRef,
		"(select * from metric_points where metric_name='heart_rate_variability' and substring(date,1,10) between "+
			fromParam+" and "+toParam+")", 1)
	receipt = strings.Replace(receipt, hrvReceiptHealthRecords, "health_records", 1)
	return "(" + receipt + ")"
}

func readinessHRVObservations(points string) string {
	observation := modelBody(semanticHRVObservationModel)
	observation = strings.Replace(observation, hrvObservationInputRef, points, 1)
	if strings.Contains(observation, "{{") || strings.Contains(observation, "{%") {
		panic("unresolved template text in the HRV observation model")
	}
	return observation
}

//go:embed briefing_night_ranges.sql
var briefingNightRanges string

// BriefingNightVitalsSQL reads the union once. A boundary night whose inputs
// depend on the original scan bounds gets a range-specific row in the same statement.
func BriefingNightVitalsSQL(columns string) string {
	const metadata = "f.span_start,f.span_end,f.first_stage_day,f.last_stage_day,"
	wide := readinessNightVitalsSQL("briefing_nights", "briefing_episodes", "briefing_points",
		"("+readinessHRVObservations("briefing_hrv")+")", "source_epochs", metadata, "night_seg")
	const edgeDates = " where wake_date = any(edge.dates))"
	const pointDays = " where substring(date,1,10) between edge.point_from and edge.point_to)"
	edges := readinessNightVitalsSQL("(select * from briefing_nights"+edgeDates, "(select * from briefing_episodes"+edgeDates,
		"(select * from briefing_points"+pointDays, "("+readinessHRVObservations("(select * from briefing_hrv"+pointDays)+")",
		"source_epochs", "", "(select span_start,span_end from night_seg where edge.provisional_edge union all "+
			"select edge.range_start,edge.range_end where not edge.provisional_edge) scoped_segments")
	return strings.NewReplacer("{{ receipt_points }}", readinessHRVReceiptPoints("$3::text", "$4::text"),
		"{{ wide }}", wide, "{{ edges }}", edges, "{{ columns }}", columns).Replace(briefingNightRanges)
}

// ReadinessNightVitalsLiveSQL is readiness_night_vitals_v1 over the live tenant tables for the wake dates
// fromParam..toParam (SQL expressions of 'YYYY-MM-DD' text). Points are read from pointFrom..pointTo
// (the wake range widened by the night window reach). Wake dates are computed in one pass.
func ReadinessNightVitalsLiveSQL(wakeFrom, wakeTo, pointFrom, pointTo string) string {
	return readinessNightVitalsLiveSQL(wakeFrom, wakeTo, pointFrom, pointTo, "")
}

// DeviceNightVitalsLiveSQL is ReadinessNightVitalsLiveSQL with asleep_hours: the
// hours the asleep stages of the night cover, each moment once, NULL without any.
// It equals window_hours on a staged night; the window of a night without
// detailed stages is the whole episode, which is not sleep by stages.
// Stored episodes end at noon: when the night touches that end, the sleep that goes
// on without a break of over an hour is added, so a late riser's night is whole.
func DeviceNightVitalsLiveSQL(wakeFrom, wakeTo, pointFrom, pointTo string) string {
	return readinessNightVitalsLiveSQL(wakeFrom, wakeTo, pointFrom, pointTo,
		`((select sum(extract(epoch from upper(u) - lower(u))) / 3600.0
		  from stage_agg a join night_seg g on g.wake_date = a.wake_date
		  cross join lateral unnest((a.asleep_cover - a.awake_cover) * g.cover) u
		  where a.wake_date = f.wake_date) + coalesce((
		  select sum(extract(epoch from upper(u) - lower(u))) / 3600.0 from (
		    select coalesce(range_agg(c.r) filter (where c.stage <> 'awake'), '{}'::tstzmultirange)
		         - coalesce(range_agg(c.r) filter (where c.stage = 'awake'), '{}'::tstzmultirange) as cover
		    from (select b.stage, b.r, bool_or(b.apart) over (order by lower(b.r), upper(b.r) rows unbounded preceding) as over_
		          from (select s.stage, x.r, lower(x.r) > coalesce(max(upper(x.r)) filter (where s.stage <> 'awake') over (order by lower(x.r), upper(x.r)
		                         rows between unbounded preceding and 1 preceding),
		                         (select upper((a.asleep_cover - a.awake_cover) * g.cover) from stage_agg a where a.wake_date = g.wake_date), g.span_end) + interval '60 minutes' as apart
		                from night n join night_seg g on g.wake_date = n.wake_date and g.span_end >= n.covered_interval_end
		                join stage_pt s on s.source = n.owner_source and s.e_at > g.span_end
		                                and s.s_at < g.span_end + interval '12 hours'
		                cross join lateral (select tstzrange(greatest(s.s_at, g.span_end), s.e_at, '[)') as r) x
		                where n.wake_date = f.wake_date) b) c
		    where not c.over_) t cross join lateral unnest(t.cover) u), 0)) as asleep_hours,`)
}

func readinessNightVitalsLiveSQL(wakeFrom, wakeTo, pointFrom, pointTo, extraColumns string) string {
	nights := "(select * from completed_night_sleep where wake_date between " + wakeFrom + " and " + wakeTo + ")"
	episodes := "(select * from completed_sleep_episode where wake_date between " + wakeFrom + " and " + wakeTo + ")"
	points := "(select * from metric_points where metric_name in ('heart_rate','sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake') and substring(date,1,10) between " +
		pointFrom + " and " + pointTo + ")"
	hrv := "(" + ReadinessHRVObservationSQL(pointFrom, pointTo) + ")"
	return readinessNightVitalsSQL(nights, episodes, points, hrv, "source_epochs", extraColumns, "night_seg")
}
