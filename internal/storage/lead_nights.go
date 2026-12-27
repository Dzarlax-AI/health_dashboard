package storage

import dbtmetrics "health-receiver/experiments/dbt_metrics"

// leadNightsSQL is completed_night_sleep of the wake dates from..to (SQL text
// expressions) with the hours of grid_sleep_days: the night of the device that leads it,
// by its own stages. The report, the usual-duration comparison and the messages of the
// day read nights here, so they name the same night as the Sleep screen.
//   - A night without such a row keeps what the phone sent, and so does one that arrived
//     after its row was computed: the row still holds the earlier part of the night.
//   - Another device brings its own epoch and completeness, where it committed them.
//   - The hash changes with the device or by a minute of sleep and more, so texts and stored
//     episodes written for the sent total are not taken for this night. A difference
//     under a minute keeps it: nothing the reader sees has changed.
//
// Writers and the device nights themselves keep reading the table.
func leadNightsSQL(from, to string) string {
	return `(select a.wake_date, a.duration_hours, a.source, a.source_epoch, a.input_hash, a.capture_completeness,
		a.duration_assessment, a.finalization_state,
		case when a.capture_completeness = 'complete' and a.duration_assessment = 'plausible' and a.finalization_state = 'final'
		     then 'eligible' else 'ineligible' end as claim_eligibility,
		a.coverage_generation, a.covered_interval_start, a.covered_interval_end, a.observed_at, a.finalized_at,
		a.algorithm_version, a.diagnostics
	from (
		select n.wake_date, g.night_hours as duration_hours, g.source,
		       case when g.source = n.source then n.source_epoch else coalesce(c.source_epoch, n.source_epoch) end as source_epoch,
		       case when g.source = n.source and abs(g.night_hours - n.duration_hours) * 60 < 1 then n.input_hash
		            else encode(sha256(convert_to(jsonb_build_array(n.input_hash, g.source, round(g.night_hours * 60))::text, 'UTF8')), 'hex') end as input_hash,
		       case when g.source = n.source then n.capture_completeness else coalesce(c.capture_completeness, n.capture_completeness) end as capture_completeness,
		       ` + dbtmetrics.CompletedNightDurationAssessmentSQL("g.night_hours") + ` as duration_assessment,
		       n.finalization_state, n.coverage_generation, n.covered_interval_start, n.covered_interval_end,
		       n.observed_at, n.finalized_at, n.algorithm_version, n.diagnostics
		  from completed_night_sleep n
		  join grid_sleep_days g on g.date = n.wake_date and g.computed_at >= n.observed_at and g.night_hours is not null
		  left join night_sleep_coverage_commitments c on c.wake_date = n.wake_date and c.source = g.source
		 where n.wake_date between ` + from + ` and ` + to + `
	) a
	union all
	select n.wake_date, n.duration_hours, n.source, n.source_epoch, n.input_hash, n.capture_completeness,
	       n.duration_assessment, n.finalization_state, n.claim_eligibility, n.coverage_generation,
	       n.covered_interval_start, n.covered_interval_end, n.observed_at, n.finalized_at, n.algorithm_version, n.diagnostics
	  from completed_night_sleep n
	 where n.wake_date between ` + from + ` and ` + to + `
	   and not exists (select 1 from grid_sleep_days g where g.date = n.wake_date and g.computed_at >= n.observed_at and g.night_hours is not null))`
}

// leadNightReferenceSQL is a WITH list: lead_nights, the nights from..to and the 30 days
// before, and lead_reference, the usual duration of each by the rule of the
// sleep_duration_reference_v1 view.
func leadNightReferenceSQL(from, to string) string {
	return `lead_nights as materialized (select * from ` + leadNightsSQL("to_char("+from+"::date - 30, 'YYYY-MM-DD')", to) + ` x),
	lead_reference as (` + dbtmetrics.SleepDurationReferenceSQL("lead_nights") + `)`
}
