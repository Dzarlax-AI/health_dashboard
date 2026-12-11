{% macro illness_hr_load_v2(inputs) %}
/*
  Illness load thresholds, version 2 (science audit stage 5; illness_hr_load_v1 stays for its parity tests).
  Same input columns as v1 plus load_hist float8[]: the measured daily loads (stress formula 4 scale, gated
  days absent) of the dates before the evaluated date, the same array on every row. A personal threshold
  replaces the fixed 1.5 / 2.0: mild = max(p90, 1.5), strong = max(p95, 2.0) of the history, so a load that
  is ordinary for this person is not "strong", and the thresholds are never lower than before. With fewer
  than min_dates measured dates the history is too short: an ok load becomes 'warmup' (no signal); a short
  history therefore never adds a signal (rule 7). Output: v1 columns plus mild_threshold, strong_threshold.
*/
with params as (
    select 14 as min_dates, 1.5::float8 as mild_floor, 2.0::float8 as strong_floor
), hist as (
    select i.day, count(h.v) as n,
           percentile_cont(0.90) within group (order by h.v) as p90,
           percentile_cont(0.95) within group (order by h.v) as p95
    from {{ inputs }} i
    left join lateral unnest(i.load_hist) as h(v) on h.v >= 0 and h.v < 'Infinity'::float8
    group by i.day
), thresholds as (
    select h.day,
           case when h.n >= p.min_dates then greatest(h.p90, p.mild_floor) end as mild_threshold,
           case when h.n >= p.min_dates then greatest(h.p95, p.strong_floor) end as strong_threshold
    from hist h cross join params p
), rows as (
    select i.day, case when i.load_state = 'ok' and t.strong_threshold is null then 'warmup' else i.load_state end as load_state,
           i.load_value, i.steps, i.steps_base, i.cal, i.cal_base, t.mild_threshold, t.strong_threshold
    from {{ inputs }} i join thresholds t on t.day = i.day
)
select day, load_state as status,
       case when load_state = 'ok' then load_value else 0 end as value,
       context as activity_context,
       load_state = 'ok' and load_value >= strong_threshold and context = 'normal' as strong_normal,
       (count(*) filter (where load_state = 'ok' and load_value >= strong_threshold and context = 'normal') over ())::int as autonomic_days,
       mild_threshold, strong_threshold
from (
    select r.*, case when r.load_state <> 'ok' or (r.steps is null and r.cal is null) then 'unknown'
                     when (r.steps is not null and r.steps_base > 0 and r.steps > r.steps_base * 1.25)
                       or (r.cal is not null and r.cal_base > 0 and r.cal > r.cal_base * 1.25) then 'high'
                     else 'normal' end as context
    from rows r
) d
{% endmacro %}
