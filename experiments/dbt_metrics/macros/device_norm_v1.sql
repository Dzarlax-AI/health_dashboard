{% macro device_norm_v1(nights) %}
-- The norm of every usable device night, rule 1. nights has one row per date,
-- channel and source: date, channel, source, epoch, value; only usable nights,
-- so a night the device could not measure is absent, never 0.
-- A value is compared only with the same device in the same epoch, including the
-- nights another device led. Window as in grid_night_z_v1: the nights D-29..D-7,
-- at least 7 of them and at least 3 in D-20..D-7. Mean and population SD; HRV on
-- the ln scale with an SD floor of ln(1.05), heart rate (asleep and resting) with
-- a floor of 1 bpm. The other channels have no floor: their SD may be 0.
-- One scan with a window frame, no self-join: rows the caller has just written
-- have no statistics, and a join over them is planned as a nested loop.
with o as (
    select date, date::date as d, channel, source, epoch,
           case when channel='hrv' then ln(value) else value end as v
    from {{ nights }} u where value > 0
), base as (
    select date, channel, source,
           coalesce(array_agg(v) over w, '{}') as vals,
           count(*) over (partition by channel, source, epoch order by d
                          range between interval '20 days' preceding and interval '7 days' preceding) as fresh
    from o
    window w as (partition by channel, source, epoch order by d
                 range between interval '29 days' preceding and interval '7 days' preceding)
), stat as (
    select b.date, b.channel, b.source, b.fresh, cardinality(b.vals) as n, m.mean, m.var
    from base b
    cross join lateral (
        select a.mean, sum((x.v-a.mean)*(x.v-a.mean) order by x.i) / count(x.v) as var
        from (select sum(y.v order by y.i) / nullif(count(y.v),0) as mean from unnest(b.vals) with ordinality y(v,i)) a
        left join unnest(b.vals) with ordinality x(v,i) on true
        group by a.mean
    ) m
)
select date, channel, source, n, fresh, mean,
       case when n >= 7 then greatest(sqrt(var),
            case when channel='hrv' then ln(1.05) when channel in ('hr','rhr') then 1.0 else 0.0 end) end as sd,
       case when n < 7 then 'cohort_warming' when fresh < 3 then 'stale' end as reason
from stat
{% endmacro %}
