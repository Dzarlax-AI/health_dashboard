{% macro stage_night_v1(rows, points, first, last, tz) %}
-- The night of a device by its own stages alone, rule 1 (plan
-- 2026-12-27-one-place-per-metric.md), for the wake dates first..last on which the
-- window of readiness_night_vitals_v1 gave no night: a pause of one to three hours
-- split it, the phone sent no episodes or no night at all, or the window held an
-- implausible one. One row per date
-- and device of rows that has such a night.
--  * Pieces of sleep less than three hours apart are one sleep, as in sleep_day_v1.
--  * The night of a date is the longest sleep whose middle is within six hours of the
--    local midnight that starts it; a sleep of at least three hours may have its middle
--    up to noon. Of equally long ones the later. A nap is never a night.
--  * Heart rate and HRV are not read from it: their window needs the episodes.
-- rows: date, source; points: metric_points.
with asked as materialized (
    select r.date, r.source from {{ rows }} r where r.date between {{ first }} and {{ last }}
), stage as materialized (
    select p.source, substring(p.metric_name from 7) as stage,
           tstzrange(t.s_at, t.s_at + (p.qty::text::numeric * 3600) * interval '1 second', '[)') as r
    from {{ points }} p
    cross join lateral (select ({{ step_instant('p.date') }}) at time zone 'UTC' as s_at) t
    where p.source in (select source from asked)
      and p.metric_name in ('sleep_deep', 'sleep_rem', 'sleep_core', 'sleep_unspecified', 'sleep_awake')
      and substring(p.date, 1, 10) between to_char({{ first }}::date - 2, 'YYYY-MM-DD') and to_char({{ last }}::date + 1, 'YYYY-MM-DD')
      and p.quality = 'ok' and p.qty > 0 and p.qty < 24
      and lower(p.units) in ('h', 'hr', 'hrs', 'hour', 'hours')
      -- A local-midnight whole-second row of a live source is a day summary, not an interval.
      and not (coalesce(p.origin, 'live') <> 'apple_health_xml' and substring(p.date, 12, 8) = '00:00:00')
      and t.s_at is not null
), device as (
    select source,
           coalesce(range_agg(r) filter (where stage <> 'awake'), '{}'::tstzmultirange)
           - coalesce(range_agg(r) filter (where stage = 'awake'), '{}'::tstzmultirange) as asleep,
           coalesce(range_agg(r) filter (where stage in ('deep', 'rem', 'core')), '{}'::tstzmultirange) as told
    from stage group by source
), piece as (
    select d.source, u as r, lower(u) >= lag(upper(u)) over (partition by d.source order by u) + interval '3 hours' as apart
    from device d cross join lateral unnest(d.asleep) u
), numbered as (
    select source, r, count(*) filter (where apart) over (partition by source order by r rows unbounded preceding) as sleep
    from piece
), sleep as (
    select source, range_agg(r) as asleep, min(lower(r)) as s_at, max(upper(r)) as e_at,
           sum(extract(epoch from upper(r) - lower(r)))::float8 / 3600 as hours
    from numbered group by source, sleep
)
select distinct on (a.date, a.source) a.date, a.source, s.asleep, s.hours,
       case when d.told && s.asleep then 'staged' else 'unspecified' end as quality
from asked a
join sleep s on s.source = a.source
join device d on d.source = a.source
cross join lateral (select a.date::date::timestamp at time zone {{ tz }} as midnight,
                           (a.date::date::timestamp + interval '12 hours') at time zone {{ tz }} as noon, s.s_at + (s.e_at - s.s_at) / 2 as middle) m
where m.middle >= m.midnight - interval '6 hours'
  and (m.middle < m.midnight + interval '6 hours' or s.hours >= 3 and m.middle < m.noon)
order by a.date, a.source, s.hours desc, s.e_at desc
{% endmacro %}
