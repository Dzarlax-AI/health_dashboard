{% macro night_state_v1(days, history, points, first, last, tz) %}
-- When a night is over and how long the person usually sleeps, rule 1 (plan
-- 2026-12-27-one-place-per-metric.md). The only place that decides it; a reader asks
-- whether over_at has come. One row per row of days.
--  * usual_hours: the median of the nights of the same device on the 28 dates before,
--    from three hours up, at least ten of them; otherwise NULL.
--  * over_at is the first of:
--      steps  half an hour after the sleep ended, once steps were counted after it;
--      usual  the end of the sleep, when the night is not shorter than usual;
--      noon   noon, half an hour after the sleep ended at the earliest;
--      day    the midnight that ends the date.
--  It depends on the data alone, never on the time of the calculation, so every path
--  that builds a day stores the same answer. When the person falls asleep again, the
--  new data moves the end of the sleep and over_at with it.
-- days: date, source, night_hours, wake_at; history: the same columns from 28 dates
-- earlier on; points: metric_points.
with day as materialized (
    select d.date, d.source, d.night_hours, d.wake_at,
           (d.date::date::timestamp + interval '12 hours') at time zone {{ tz }} as noon,
           (d.date::date + 1)::timestamp at time zone {{ tz }} as next_midnight
    from {{ days }} d where d.date between {{ first }} and {{ last }}
), step as materialized (
    -- The start of every counted walk, by its own time and not by the hour it falls in.
    select ({{ step_instant('p.date') }}) at time zone 'UTC' as at
    from {{ points }} p
    where p.metric_name = 'step_count' and p.qty > 0 and p.quality = 'ok'
      and substring(p.date, 1, 10) between to_char({{ first }}::date - 1, 'YYYY-MM-DD') and to_char({{ last }}::date + 1, 'YYYY-MM-DD')
), known as (
    select d.*,
           (select min(s.at) from step s where s.at >= d.wake_at and s.at < d.next_midnight) as step_at,
           (select case when count(*) >= 10 then percentile_cont(0.5) within group (order by h.night_hours) end
              from {{ history }} h
             where h.source = d.source and h.night_hours >= 3
               and h.date between to_char(d.date::date - 28, 'YYYY-MM-DD') and to_char(d.date::date - 1, 'YYYY-MM-DD')) as usual_hours
    from day d
)
select k.date, k.usual_hours, o.over_at, o.reason as over_reason
from known k
cross join lateral (
    select v.at as over_at, v.reason
    from (values ('usual', case when k.night_hours >= k.usual_hours then k.wake_at end, 1),
                 ('steps', case when k.step_at is not null then greatest(k.wake_at + interval '30 minutes', k.step_at) end, 2),
                 ('noon', greatest(k.noon, k.wake_at + interval '30 minutes'), 3),
                 ('day', k.next_midnight, 4)) v(reason, at, ord)
    where v.at is not null
    order by v.at, v.ord limit 1
) o
{% endmacro %}
