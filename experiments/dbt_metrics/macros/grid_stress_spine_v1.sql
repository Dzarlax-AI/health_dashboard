{% macro grid_stress_spine_v1(dates, tz, now) %}
-- Unified grid rule 3 (day stress): the real local hours of every date, one
-- row per wall hour (date, local_hour). The hours of D are the instants in
-- [local midnight D, local midnight D+1): 23 on a spring-forward day (the
-- missing hour gets no row), 25 on a fall-back day, where the repeated hour is
-- one row at its later instant (repeated = true). Only hours that have ended
-- by now. t is the end of the hour, the instant the hour's cut is taken at.
with inst as (
    select d.date, g as hour_utc, extract(hour from g at time zone {{ tz }})::int as local_hour
    from {{ dates }} d
    cross join lateral generate_series((d.date::date)::timestamp at time zone {{ tz }},
        ((d.date::date + 1)::timestamp at time zone {{ tz }}) - interval '1 hour', interval '1 hour') g
)
select date, local_hour, max(hour_utc) as hour_utc, max(hour_utc) + interval '1 hour' as t,
       count(*) > 1 as repeated
from inst
where hour_utc + interval '1 hour' <= {{ now }}
group by date, local_hour
{% endmacro %}
