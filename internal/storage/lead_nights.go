package storage

import (
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// leadNightsSQL is the nights of the wake dates from..to (SQL text expressions) in the
// columns of completed_night_sleep: the hours, the device and the state of
// grid_sleep_days. The report, the usual-duration comparison and the messages of the day
// read nights here, so they name the same night as the Sleep screen.
//   - A night is final and complete once it is over (over_at, night_state_v1), and
//     provisional and partial until then. The mark of the phone does not decide it: the
//     phone confirms a night after noon. Whether a night may enter a norm is its plausible
//     duration.
//   - A night that arrived after its row was computed keeps what the phone sent until the
//     row is computed again, seconds later.
//   - The hash follows what the reader sees: the device, the times and the minutes. A
//     repeated upload or the passing of time changes no hash.
//
// Writers and the device nights themselves keep reading completed_night_sleep.
func leadNightsSQL(from, to string) string {
	minutes := func(column string) string { return "round(g." + column + " * 60)" }
	return `(select a.wake_date, a.duration_hours, a.source, a.source_epoch, a.input_hash, a.capture_completeness,
		a.duration_assessment, a.finalization_state,
		case when a.capture_completeness = 'complete' and a.duration_assessment = 'plausible' and a.finalization_state = 'final'
		     then 'eligible' else 'ineligible' end as claim_eligibility,
		a.coverage_generation, a.covered_interval_start, a.covered_interval_end, a.observed_at,
		case when a.finalization_state = 'final' then coalesce(a.finalized_at, a.observed_at) end as finalized_at,
		a.algorithm_version, a.diagnostics
	from (
		select g.date as wake_date, g.night_hours as duration_hours, g.source,
		       coalesce(case when g.source = n.source then n.source_epoch end, c.source_epoch,
		                (select l.source_epoch from night_sleep_coverage_commitments l where l.source = g.source order by l.wake_date desc limit 1),
		                n.source_epoch, 'unknown') as source_epoch,
		       encode(sha256(convert_to(jsonb_build_array(g.date, g.source, ` + minutes("night_hours") + `,
		              extract(epoch from date_trunc('minute', g.sleep_at)), extract(epoch from date_trunc('minute', g.wake_at)),
		              ` + minutes("deep_hours") + `, ` + minutes("rem_hours") + `, ` + minutes("core_hours") + `, ` + minutes("awake_hours") + `)::text, 'UTF8')), 'hex') as input_hash,
		       case when g.over_at > now() then 'partial' else 'complete' end as capture_completeness,
		       ` + dbtmetrics.CompletedNightDurationAssessmentSQL("g.night_hours") + ` as duration_assessment,
		       case when g.over_at > now() then 'provisional' else 'final' end as finalization_state,
		       n.coverage_generation, n.covered_interval_start, n.covered_interval_end,
		       coalesce(n.observed_at, g.computed_at) as observed_at, g.over_at as finalized_at,
		       coalesce(n.algorithm_version, ` + sqlTextLiteral(CompletedNightSleepAlgorithmVersion) + `) as algorithm_version,
		       coalesce(n.diagnostics, '{}'::jsonb) as diagnostics
		  from grid_sleep_days g
		  left join completed_night_sleep n on n.wake_date = g.date
		  left join night_sleep_coverage_commitments c on c.wake_date = g.date and c.source = g.source
		 where g.date between ` + from + ` and ` + to + ` and g.night_hours is not null
		   and (n.wake_date is null or g.computed_at >= n.observed_at)
		union all
		select n.wake_date, n.duration_hours, n.source, n.source_epoch, n.input_hash, n.capture_completeness,
		       n.duration_assessment, case when n.capture_completeness = 'partial' then 'provisional' else 'final' end,
		       n.coverage_generation, n.covered_interval_start, n.covered_interval_end, n.observed_at, n.finalized_at,
		       n.algorithm_version, n.diagnostics
		  from completed_night_sleep n
		 where n.wake_date between ` + from + ` and ` + to + `
		   and not exists (select 1 from grid_sleep_days g where g.date = n.wake_date and g.computed_at >= n.observed_at and g.night_hours is not null)
	) a)`
}

// nightOpenSQL says whether the night of a wake date (SQL text) may still go on at an
// instant (SQL timestamptz). A date whose row is not computed yet goes by the phone.
func nightOpenSQL(date, at string) string {
	return `coalesce((select g.over_at > ` + at + ` from grid_sleep_days g where g.date = ` + date + `),
		(select c.capture_completeness = '` + health.NightCapturePartial + `' from completed_night_sleep c where c.wake_date = ` + date + `), false)`
}

// leadNightReferenceSQL is a WITH list: lead_nights, the nights from..to and the 28 days
// before, and lead_reference, the usual duration of each night. The duration is
// usual_hours of grid_sleep_days (night_state_v1), the only place that computes it; the
// count and the list of its nights are told beside it.
func leadNightReferenceSQL(from, to string) string {
	return `lead_nights as materialized (select * from ` + leadNightsSQL("to_char("+from+"::date - 28, 'YYYY-MM-DD')", to) + ` x),
	lead_reference as (` + usualSleepSQL("lead_nights") + `)`
}

// usualSleepSQL is the usual duration of each night of the relation nights.
func usualSleepSQL(nights string) string {
	return `select n.wake_date, n.source, n.source_epoch, n.algorithm_version,
		to_char(n.wake_date::date - 28, 'YYYY-MM-DD') as window_start, n.wake_date as window_end_exclusive,
		h.eligible_nights, g.usual_hours as reference_hours, '` + health.SleepComparisonRuleVersion + `'::text as rule_version, h.history_version
	from ` + nights + ` n
	left join grid_sleep_days g on g.date = n.wake_date and g.source = n.source
	cross join lateral (
		select count(*)::int as eligible_nights,
		       encode(sha256(convert_to(coalesce(jsonb_agg(jsonb_build_array(p.date, p.night_hours) order by p.date)::text, '[]'), 'UTF8')), 'hex') as history_version
		  from grid_sleep_days p
		 where p.source = n.source and p.night_hours >= 3
		   and p.date >= to_char(n.wake_date::date - 28, 'YYYY-MM-DD') and p.date < n.wake_date) h`
}
