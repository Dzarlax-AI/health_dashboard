{% macro norm_shift_v1(daily, illness, dates, previous) %}
-- When the personal activity norm has moved, rule 1. The norm is half steps and
-- half active energy, as in the load ring: the medians of the 28 days before.
--  * A shift: the norm differs from the last announced one by 15% or more, each
--    half of the window by 7.5% or more the same way, for 7 days in a row.
--  * No shift within 28 days of the last one, and within 56 days the other way.
--  * 23 of the 28 days must come from one kind of device and 20 must have both
--    channels; another device silently becomes the new starting point.
--  * A drop is not called while a strong illness signal is in the 28 days or today.
-- dates must be consecutive. previous holds at most one row, the stored state of
-- the day before the first date, so a rebuild continues where the history stands.
with recursive params as (
    select 0.15 as shift, 0.075 as half_shift, 7 as hold_days, 28 as gap_days, 56 as reverse_gap_days
), asked as materialized (
    select date, date::date as d, row_number() over (order by date) as n from {{ dates }} a
), source_days as materialized (
    select date::date as d, case when steps > 0 then steps::float8 end as steps,
           case when active_kcal > 0 then active_kcal::float8 end as kcal,
           case when source_mode = 'phone_only' then 'phone' else 'watch' end as device
    from {{ daily }} m
), medians as materialized (
    select a.n, a.date, a.d, count(*) filter (where s.steps is not null and s.kcal is not null) >= 20 as paired,
           case when count(s.steps) >= 20 then percentile_cont(0.5) within group (order by s.steps) end as steps,
           case when count(s.kcal) >= 20 then percentile_cont(0.5) within group (order by s.kcal) end as kcal,
           case when count(s.steps) filter (where s.d >= a.d - 14) >= 10 then percentile_cont(0.5) within group (order by s.steps) filter (where s.d >= a.d - 14) end as steps_new,
           case when count(s.kcal) filter (where s.d >= a.d - 14) >= 10 then percentile_cont(0.5) within group (order by s.kcal) filter (where s.d >= a.d - 14) end as kcal_new,
           case when count(s.steps) filter (where s.d < a.d - 14) >= 10 then percentile_cont(0.5) within group (order by s.steps) filter (where s.d < a.d - 14) end as steps_old,
           case when count(s.kcal) filter (where s.d < a.d - 14) >= 10 then percentile_cont(0.5) within group (order by s.kcal) filter (where s.d < a.d - 14) end as kcal_old,
           case when count(*) filter (where s.device = 'phone') >= 23 then 'phone'
                when count(*) filter (where s.device = 'watch') >= 23 then 'watch' end as device,
           exists (select 1 from {{ illness }} i where i.confidence = 'high' and i.date::date between a.d - 28 and a.d) as ill
    from asked a left join source_days s on s.d between a.d - 28 and a.d - 1
    group by a.n, a.date, a.d
), walk as (
    select 0::bigint as n, null::text as date, p.ref_steps::float8 as ref_steps, p.ref_kcal::float8 as ref_kcal, p.ref_device::text as ref_device,
           p.run::int as run, p.last_shift::date as last_shift, p.last_direction::int as last_direction,
           null::float8 as index_pct, 0 as direction, null::float8 as old_steps, null::float8 as old_kcal
    from (select 1) one left join {{ previous }} p on true
    union all
    select m.n, m.date,
           case when z.called <> 0 or x.restart then m.steps else w.ref_steps end,
           case when z.called <> 0 or x.restart then m.kcal else w.ref_kcal end,
           case when x.restart then m.device else w.ref_device end,
           case when z.called <> 0 then 0 else r.run end,
           case when z.called <> 0 then m.d else w.last_shift end,
           case when z.called <> 0 then z.called else w.last_direction end,
           100 * x.idx, z.called,
           case when z.called <> 0 then w.ref_steps end, case when z.called <> 0 then w.ref_kcal end
    from walk w join medians m on m.n = w.n + 1 cross join params p
    cross join lateral (
        select ok.usable, coalesce(ok.usable and (w.ref_steps is null or w.ref_device <> m.device), false) as restart,
               case when ok.usable and w.ref_device = m.device then 0.5*m.steps/w.ref_steps + 0.5*m.kcal/w.ref_kcal end as idx
        from (select m.paired and m.device is not null and m.steps is not null and m.kcal is not null as usable) ok
    ) x
    cross join lateral (
        select case when x.idx >= 1 + p.shift then 1 when x.idx <= 1 - p.shift and not m.ill then -1 else 0 end as side
    ) s
    cross join lateral (
        select case when s.side <> 0
                     and ((0.5*m.steps_new/w.ref_steps + 0.5*m.kcal_new/w.ref_kcal) - 1) * s.side >= p.half_shift
                     and ((0.5*m.steps_old/w.ref_steps + 0.5*m.kcal_old/w.ref_kcal) - 1) * s.side >= p.half_shift
                    then case when coalesce(w.run,0) * s.side >= 0 then coalesce(w.run,0) + s.side else s.side end
                    else 0 end as run
    ) r
    cross join lateral (
        select case when abs(r.run) >= p.hold_days
                     and (w.last_shift is null or m.d - w.last_shift >= case when w.last_direction = -s.side then p.reverse_gap_days else p.gap_days end)
                    then s.side else 0 end as called
    ) z
)
select date, ref_steps, ref_kcal, ref_device, run::smallint as run, last_shift::text as last_shift,
       last_direction::smallint as last_direction, index_pct, direction::smallint as direction, old_steps, old_kcal
from walk where n > 0
{% endmacro %}
