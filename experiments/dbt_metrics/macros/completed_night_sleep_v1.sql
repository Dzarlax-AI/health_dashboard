{% macro completed_night_sleep_v1(inputs) %}
-- The state of the night record a phone sent. A complete record is final at once: the phone
-- marks a night complete only after its window closed. Readers do not decide by it whether
-- the night is over: that is over_at of grid_sleep_days (night_state_v1).
with normalized as (
    select i.*,
           case when capture_completeness='partial' then 'partial'
                when capture_completeness='complete' and coalesce(coverage_generation,'')<>''
                 and covered_interval_start is not null and covered_interval_end>covered_interval_start then 'complete'
                else 'unknown' end as capture_state,
           {{ completed_night_duration_assessment_v1('duration_hours') }} as duration_assessment
    from {{ inputs }} i
)
select *, case when capture_state='complete' then 'final' else 'provisional' end as finalization_state,
       case when capture_state='complete' and duration_assessment='plausible'
            then 'eligible' else 'ineligible' end as claim_eligibility,
       case when capture_state='complete' then coalesce(existing_finalized_at, finalized_at_fallback, decision_at) end as finalized_at
from normalized
{% endmacro %}
