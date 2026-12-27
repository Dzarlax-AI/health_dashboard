{% macro night_device_pick_v1(nights, leads, first, last) %}
-- The device each night channel is read from, rule 3 (plan
-- 2026-12-22-lead-device-and-norms.md, "The night's value"), for the wake dates
-- first..last. One row per date, channel (hr, hrv, sleep, resp, spo2, wrist) and device with a value;
-- picked marks the one a reader shows, the others are the devices' own nights,
-- from which each norm is built.
--  * The device that leads the night, when it has a value.
--  * Otherwise another device, first one whose own norm is ready, so the value can
--    be compared: a watch, a ring, the rest, a phone; then more samples.
-- A channel the lead does not measure is read from a device that does; without one
-- there is no row, which is not a gap.
-- Sleep is the time asleep by the device's own stages; a night whose stages cannot
-- be read falls back to the total the same device sent (method 'sent'), which may
-- count overlapping stages twice, so a device whose own
-- norm is ready and that has stages goes first (stages without a norm do not), and a total
-- over 14 hours (completed_night_duration_assessment_v1) is not a night.
-- A night whose stages are implausibly short or long goes last too, with the hours by
-- its stages (rule 3): the same number the sleep of the day shows.
-- nights: grid_device_nights from first - 29 days on; leads: date, source of the night role.
with v as (
    select d.date, d.date::date as d, d.channel, d.source, d.epoch,
           case when d.channel = 'sleep' then coalesce(case when d.reason is null or d.value <= 14 then d.value end, case when d.sent_hours <= 14 then d.sent_hours end) else d.value end as value,
           case d.channel when 'hr' then 'median' when 'hrv' then 'sdnn' when 'resp' then 'mean' when 'spo2' then 'mean' when 'wrist' then 'last'
                else case when d.reason is null and d.value > 0 then 'stages' else 'sent' end end as method,
           d.n, d.hours_hit, d.coverage, d.window_hours, d.quality, d.points_version,
           d.norm_nights is not null and d.norm_reason is null as norm_ready
    from {{ nights }} d where d.channel in ('hr', 'hrv', 'sleep', 'resp', 'spo2', 'wrist')
), own as (
    -- readiness_score_v8 compares a night with at least 8 other nights of its series.
    select v.*, case when channel = 'sleep'
                     then count(*) over (partition by channel, source order by d
                                         range between interval '29 days' preceding and interval '1 day' preceding) >= 8
                     else norm_ready end as ready
    from v where value > 0
), kinds as materialized (
    select source, {{ device_kind_v1('source') }} as kind from (select distinct source from own) s
)
select o.date, o.channel, o.source, o.epoch, o.value, o.method, o.n, o.hours_hit, o.coverage, o.window_hours,
       o.quality, o.points_version,
       row_number() over (partition by o.date, o.channel
           order by o.method <> 'sent' and coalesce(l.source = o.source, false) desc,
                    o.method <> 'sent' and o.ready desc,
                    coalesce(l.source = o.source, false) desc, o.ready desc,
                    case k.kind when 'watch' then 0 when 'ring' then 1 when 'phone' then 3 else 2 end,
                    o.n desc nulls last, o.source collate "C") = 1 as picked
from own o
join kinds k on k.source = o.source
left join {{ leads }} l on l.date = o.date
where o.date between {{ first }} and {{ last }}
{% endmacro %}
