{% macro sleep_day_v1(picks, nights, points, sent, first, last, tz) %}
-- The sleep of one calendar day, rule 3: the night and the naps of the one device the
-- night is read from (plans 2026-12-22-lead-device-and-norms.md, PR 4b, and
-- 2026-12-27-one-place-per-metric.md). The only place of the duration, the falling
-- asleep and the waking of a night: every reader takes them from here. One row per date
-- first..last on which a device recorded sleep.
--  * method 'stages': by that device's own stages; sleep_at and wake_at are the ends of
--    the very moments night_hours counts.
--  * method 'sent': the device tells no stages. night_hours is the main night it sent
--    (never the day total, which counts naps), or NULL when it sent none; the times are
--    unknown, never a default. A sleep over 14 hours by its stages is read this way too.
--  * The night is the moments its device night was counted from (nights.asleep), so
--    night_hours equals the hours readiness reads.
--  * Everything else the device recorded as sleep is a nap. Pieces less than three
--    hours apart are one sleep, on the local date it ended, and a rest of less than
--    five minutes is none; so the evening half of
--    a broken night never becomes a nap of the day before.
--  * Every moment counts once: awake beats every stage, then deep, rem, core and
--    unspecified. The stages of a row add up to its total.
--  * A stage the night did not have is 0 when the device recorded intervals of it on
--    one of the 30 dates before (rule 2); otherwise it is NULL: the device may not tell it.
--  * awake is the time awake between falling asleep and getting up, naps included;
--    NULL when the device told no stage apart, because then it is not known.
-- picks: date, source, value of the picked nights; nights: the sleep rows of
-- grid_device_nights from three days around; points: metric_points; sent: date, source,
-- hours (the main night each device sent), total (the day, naps included) and deep, rem, core, unspecified, awake (the
-- totals it sent for the date).
with chosen as materialized (
    select date, source, value from {{ picks }} p
), pick as materialized (
    select c.date, c.source from chosen c
    where exists (select 1 from {{ nights }} n where n.date = c.date and n.source = c.source and n.asleep is not null and n.value <= 14)
), known as (
    select n.source, range_agg(n.asleep) as r from {{ nights }} n
    where n.asleep is not null and n.source in (select source from pick)
    group by n.source
), stage as materialized (
    select p.source, substring(p.metric_name from 7) as stage,
           tstzrange(t.s_at, t.s_at + (p.qty::text::numeric * 3600) * interval '1 second', '[)') as r
    from {{ points }} p
    cross join lateral (select ({{ step_instant('p.date') }}) at time zone 'UTC' as s_at) t
    where p.source in (select source from pick)
      and p.metric_name in ('sleep_deep', 'sleep_rem', 'sleep_core', 'sleep_unspecified', 'sleep_awake')
      and substring(p.date, 1, 10) between to_char({{ first }}::date - 2, 'YYYY-MM-DD') and to_char({{ last }}::date + 1, 'YYYY-MM-DD')
      and p.quality = 'ok' and p.qty > 0 and p.qty < 24
      and lower(p.units) in ('h', 'hr', 'hrs', 'hour', 'hours')
      -- A local-midnight whole-second row of a live source is a day summary, not an interval.
      and not (coalesce(p.origin, 'live') <> 'apple_health_xml' and substring(p.date, 12, 8) = '00:00:00')
      and t.s_at is not null
), device as (
    select source,
           coalesce(range_agg(r) filter (where stage = 'deep'), '{}'::tstzmultirange) as deep,
           coalesce(range_agg(r) filter (where stage = 'rem'), '{}'::tstzmultirange) as rem,
           coalesce(range_agg(r) filter (where stage = 'core'), '{}'::tstzmultirange) as core,
           coalesce(range_agg(r) filter (where stage <> 'awake'), '{}'::tstzmultirange) as asleep,
           coalesce(range_agg(r) filter (where stage = 'awake'), '{}'::tstzmultirange) as awake
    from stage group by source
), piece as (
    select d.source, u as r, lower(u) >= lag(upper(u)) over (partition by d.source order by u) + interval '3 hours' as apart
    from device d
    cross join lateral unnest(d.asleep - d.awake) u
), sleep_piece as (
    select source, r, count(*) filter (where apart) over (partition by source order by r rows unbounded preceding) as sleep
    from piece
), sleep as (
    -- Whole sleeps first, nights included: what is left of one goes to the date the
    -- whole of it ended.
    select source, range_agg(r) as r, to_char(max(upper(r)) at time zone {{ tz }}, 'YYYY-MM-DD') as date
    from sleep_piece group by source, sleep
), nap as (
    select x.source, x.date, x.r - coalesce(k.r, '{}'::tstzmultirange) as r
    from sleep x left join known k on k.source = x.source
), nap_day as (
    select n.source, n.date, range_agg(n.r) as r, range_agg(tstzrange(lower(n.r), upper(n.r), '[)')) as span
    from nap n
    -- Two sources of the same edge differ by fractions of a second; that is no sleep.
    where (select sum(upper(u) - lower(u)) from unnest(n.r) u) >= interval '5 minutes'
    group by n.source, n.date
), day as (
    select p.date, p.source, n.quality, lower(n.asleep) as sleep_at, upper(n.asleep) as wake_at,
           (select sum(extract(epoch from upper(u) - lower(u))) from unnest(n.asleep) u)::float8 / 3600 as night_hours, n.provisional,
           n.asleep + coalesce(x.r, '{}'::tstzmultirange) as cover,
           coalesce(x.r, '{}'::tstzmultirange) as nap,
           tstzmultirange(tstzrange(lower(n.asleep), upper(n.asleep), '[)')) + coalesce(x.span, '{}'::tstzmultirange) as span
    from pick p
    join {{ nights }} n on n.date = p.date and n.source = p.source and n.asleep is not null
    left join nap_day x on x.date = p.date and x.source = p.source
    where p.date between {{ first }} and {{ last }}
), part as (
    select y.*, h.nap_hours, h.deep, h.rem, h.core, h.awake
    from day y
    join device d on d.source = y.source
    cross join lateral (
        select coalesce(sum(extract(epoch from upper(u) - lower(u))) filter (where k = 'nap'), 0)::float8 / 3600 as nap_hours,
               coalesce(sum(extract(epoch from upper(u) - lower(u))) filter (where k = 'deep'), 0)::float8 / 3600 as deep,
               coalesce(sum(extract(epoch from upper(u) - lower(u))) filter (where k = 'rem'), 0)::float8 / 3600 as rem,
               coalesce(sum(extract(epoch from upper(u) - lower(u))) filter (where k = 'core'), 0)::float8 / 3600 as core,
               coalesce(sum(extract(epoch from upper(u) - lower(u))) filter (where k = 'awake'), 0)::float8 / 3600 as awake
        from (values ('nap', y.nap), ('deep', y.cover * d.deep), ('rem', y.cover * (d.rem - d.deep)),
                     ('core', y.cover * (d.core - d.deep - d.rem)), ('awake', d.awake * y.span - y.cover)) v(k, mr)
        cross join lateral unnest(v.mr) u
    ) h
)
select date, source, 'stages' as method, sleep_at, wake_at, night_hours, nap_hours, night_hours + nap_hours as total_hours,
       case when deep > 0 or told.deep_told then deep end as deep_hours,
       case when rem > 0 or told.rem_told then rem end as rem_hours,
       case when core > 0 or told.core_told then core end as core_hours,
       case when night_hours + nap_hours - deep - rem - core > 0.001 then night_hours + nap_hours - deep - rem - core end as unspecified_hours,
       case when quality = 'staged' or awake > 0 then awake end as awake_hours, provisional
from part
cross join lateral (
    -- Read only for a staged night without one of the stages.
    select coalesce(bool_or(q.metric_name = 'sleep_deep'), false) as deep_told,
           coalesce(bool_or(q.metric_name = 'sleep_rem'), false) as rem_told,
           coalesce(bool_or(q.metric_name = 'sleep_core'), false) as core_told
    from {{ points }} q
    where part.quality = 'staged' and least(part.deep, part.rem, part.core) = 0
      and q.source = part.source and q.metric_name in ('sleep_deep', 'sleep_rem', 'sleep_core')
      and q.quality = 'ok' and q.qty > 0 and q.qty < 24
      and lower(q.units) in ('h', 'hr', 'hrs', 'hour', 'hours')
      and not (coalesce(q.origin, 'live') <> 'apple_health_xml' and substring(q.date, 12, 8) = '00:00:00')
      and substring(q.date, 1, 10) between to_char(part.date::date - 30, 'YYYY-MM-DD') and to_char(part.date::date - 1, 'YYYY-MM-DD')
) told
union all
select c.date, c.source, 'sent', null, null, s.hours, case when s.hours is not null then greatest(coalesce(s.total, c.value) - s.hours, 0) end,
       greatest(c.value, s.hours, s.total), s.deep, s.rem, s.core, s.unspecified, s.awake, n.provisional
from chosen c
join {{ nights }} n on n.date = c.date and n.source = c.source
left join {{ sent }} s on s.date = c.date and s.source = c.source
where c.date between {{ first }} and {{ last }}
  and not exists (select 1 from pick p where p.date = c.date)
{% endmacro %}
