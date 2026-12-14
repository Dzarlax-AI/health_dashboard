{% macro chip_recovery_sleep_v1(inputs) %}
-- sleep #32: debt = sum(goal - hours) over nights with a known plausible duration (staged or coarse);
-- unknown nights contribute nothing, and fewer than 3 known nights of 7 give no value.
select i.case_id, case when s.known_nights >= 3 then s.goal * s.known_nights - s.slept end as debt_hours,
       s.mean_confidence, s.low_days, coalesce(s.class_counts, '{}'::jsonb) as class_counts
from {{ inputs }} i
cross join lateral (
    with assessments as (
        select a.* from jsonb_to_recordset(case when jsonb_typeof(i.days) = 'array' then i.days end)
            as a(day date, total double precision, goal_hours double precision, class text, confidence double precision, low boolean, class_only boolean)
        where a.day between greatest(i.as_of_date - 6, i.epoch_start) and i.as_of_date
    )
    select coalesce(sum(total order by day desc) filter (where total between {{ sleep_plausible_min_hours() }} and 14), 0) as slept,
           count(*) filter (where total between {{ sleep_plausible_min_hours() }} and 14)::int as known_nights,
           coalesce(max(goal_hours), 7.0::double precision) as goal,
           -- Only archived receipts used the arithmetic mean of ordinal capture ranks.
           case when not coalesce(bool_or(class_only),false) then avg(confidence order by day desc) end as mean_confidence,
           count(*) filter (where low)::int as low_days,
           (select jsonb_object_agg(class, n) from
               (select class, count(*) as n from assessments where class is not null group by class) counts) as class_counts,
           count(*) as n, count(distinct day) as distinct_days,
           count(*) filter (where class is null or confidence is null or low is null) as incomplete
    from assessments
) s
where jsonb_typeof(i.days) = 'array' and s.incomplete = 0 and s.n = s.distinct_days
  and s.n = greatest(0, i.as_of_date - greatest(i.as_of_date - 6, i.epoch_start) + 1)
{% endmacro %}
