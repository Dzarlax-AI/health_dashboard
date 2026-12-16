{% macro grid_daily_measured_v1(hourly) %}
-- Measured layer, rule 1: the day is the sum of its measured hours. Wear is
-- read from heart rate: an hour counts as worn when at least 6 of its twelve
-- 5-minute slots have a sample; a day is low_wear when fewer than 7 of the 14
-- daytime hours (08:00-21:59) are worn. A phone-only day has no watch hour.
select date,
       sum(steps)::real as steps, sum(active_kcal)::real as active_kcal, sum(exercise_min)::real as exercise_min,
       count(*)::smallint as hours_with_data,
       count(*) filter (where hr_slots >= 6)::smallint as worn_hours,
       (5*sum(hr_slots))::integer as wear_minutes,
       count(*) filter (where hr_slots >= 6 and local_hour between 8 and 21) < 7 as low_wear,
       case when bool_or(source_mode in ('watch_and_phone','watch_only')) and bool_or(source_mode in ('watch_and_phone','phone_only')) then 'watch_and_phone'
            when bool_or(source_mode in ('watch_and_phone','watch_only')) then 'watch_only'
            when bool_or(source_mode = 'phone_only') then 'phone_only' else 'other' end as source_mode,
       min(ingestion) as ingestion,
       1 as rule_version
from {{ hourly }}
group by date
{% endmacro %}
