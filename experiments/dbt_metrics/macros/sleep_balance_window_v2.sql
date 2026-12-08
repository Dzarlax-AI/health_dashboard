{% macro sleep_balance_window_v2(periods) %}
-- v2 (sleep #32, plan 5a p.3): balance over measured periods only; returned from 6 of 14 measured.
select profile,capture,wake_date,min(period_day) as window_start_date,max(ends_at) as calculated_through,
       count(*) filter(where reason is null)::int as measured_periods,
       14 as required_periods,
       case when count(*) filter(where reason is null)=14 then 'complete'
            when count(*) filter(where reason is null)>=6 then 'partial' else 'incomplete' end as state,
       case when count(*) filter(where reason is null)<14
                 and count(*) filter(where reason is null)>=6
                 or bool_or(assessment='outlier') filter(where reason is null)
            then 'low' else 'normal' end as confidence,
       case when count(*) filter(where reason is null)<6
            then (array_agg(reason order by period_day desc) filter(where reason is not null))[1] end as incomplete_reason,
       max(period_day) filter(where reason is null) as last_complete_date,
       case when count(*) filter(where reason is null)>=6
            then sum(total_hours-goal_hours order by period_day) filter(where reason is null) end as balance_hours,
       case when count(*) filter(where reason is null)=0
            then case when count(distinct goal_source)=1 then min(goal_source) else 'mixed' end
            when count(distinct goal_source) filter(where reason is null)=1
            then min(goal_source) filter(where reason is null) else 'mixed' end as goal_source
from {{ periods }}
group by profile,capture,wake_date
{% endmacro %}
