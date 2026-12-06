{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- Monitor tiles of insight_day/1 for the receipt day (age 0) and the day before
-- (age 1; the findings need yesterday's state). Everything comes from the
-- receipt series. Personal norm: median and MAD * 1.4826 of the 30 days before
-- the tile day. Usual range: median -/+ max(z * sd, min_delta).
-- Order of the reasons for "insufficient": no_value_today, few_samples,
-- zero_spread, implausible.
with tiles as (
    select r.input_hash, r.d, r.policy, a.age, r.d - a.age as ref_day,
           m.cfg, m.ord::int as ord, m.cfg->>'key' as key
    from {{ ref('insight_receipts_v1') }} r
    cross join (values (0), (1)) a(age)
    cross join lateral jsonb_array_elements(r.policy->'monitor') with ordinality m(cfg, ord)
), samples as (
    select t.input_hash, t.age, t.key, s.value
    from tiles t
    join {{ ref('insight_series_v1') }} s
      on s.input_hash = t.input_hash and s.key = t.key and s.usable
     and s.day between t.ref_day - (t.policy->>'window_days')::int and t.ref_day - 1
), stats as (
    {{ insight_baseline_stats() }}
), observed as (
    select t.input_hash, t.d, t.age, t.ref_day, t.ord, t.key, t.cfg,
           (t.cfg->>'min_delta')::float8 as min_delta,
           (t.cfg->>'max_jump')::float8 as max_jump,
           (t.cfg->>'deviation')::boolean is true as deviation,
           (t.policy->>'z')::float8 as z,
           case when t.key = 'sleep_duration' then (t.policy->>'sleep_min_nights')::int
                else (t.policy->>'min_samples')::int end as min_samples,
           coalesce(st.sample_count, 0) as n, st.median, st.sd,
           v0.value as v, v1.value as v_prev, lastv.value as last_value, lastv.day as last_day
    from tiles t
    left join stats st on st.input_hash = t.input_hash and st.age = t.age and st.key = t.key
    left join {{ ref('insight_series_v1') }} v0
      on v0.input_hash = t.input_hash and v0.key = t.key and v0.day = t.ref_day and v0.usable
    left join {{ ref('insight_series_v1') }} v1
      on v1.input_hash = t.input_hash and v1.key = t.key and v1.day = t.ref_day - 1 and v1.usable
    left join lateral (
        select l.value, l.day from {{ ref('insight_series_v1') }} l
        where l.input_hash = t.input_hash and l.key = t.key and l.usable and l.day <= t.ref_day
        order by l.day desc limit 1
    ) lastv on true
), judged as (
    select o.*,
           greatest(o.z * o.sd, o.min_delta) as spread,
           o.max_jump is not null and abs(o.v - o.median) > o.max_jump
             and not (o.v_prev is not null and abs(o.v_prev - o.median) > o.max_jump
                      and sign(o.v_prev - o.median) = sign(o.v - o.median)) as implausible
    from observed o
), stated as (
    select j.*,
           case when j.v is null then 'insufficient'
                when j.n < j.min_samples then 'insufficient'
                when j.sd is null or j.sd = 0 then 'insufficient'
                when j.implausible then 'insufficient'
                when j.v > j.median + j.spread then 'above'
                when j.v < j.median - j.spread then 'below'
                else 'usual' end as state,
           case when j.v is null then 'no_value_today'
                when j.n < j.min_samples then 'few_samples'
                when j.sd is null or j.sd = 0 then 'zero_spread'
                when j.implausible then 'implausible' end as state_reason
    from judged j
)
select input_hash, age, ord, key,
       cfg->>'domain' as domain, cfg->>'category' as category,
       (cfg->>'signal')::boolean is true as signal,
       cfg->>'adverse' as adverse_dir, cfg->>'unit' as unit,
       (cfg->>'decimals')::int as decimals, cfg->>'explanation_key' as explanation_key,
       state, state_reason,
       ((state = 'above' and cfg->>'adverse' = 'above') or (state = 'below' and cfg->>'adverse' = 'below')) as adverse,
       v, median, sd, n as sample_count, spread, deviation,
       case when state in ('usual', 'above', 'below') then median - spread end as usual_low,
       case when state in ('usual', 'above', 'below') then median + spread end as usual_high,
       -- Tile value: the day's value (a deviation from the median for
       -- temperature); the last known value when today has none; nothing for an
       -- implausible jump. A deviation has no value until a baseline exists:
       -- an absolute reading in a "degrees from usual" field would mislead, and so
       -- would a deviation from fewer than min_samples days.
       case when state_reason = 'implausible' then null
            when deviation and (median is null or n < min_samples) then null
            when v is not null then case when deviation then v - median else v end
            else case when deviation then last_value - median else last_value end end as shown_value,
       case when v is not null then ref_day else last_day end as as_of,
       case when sd > 0 then abs(v - median) / sd end as z_abs
from stated
