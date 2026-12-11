{% macro illness_hr_load_v2(inputs) %}
/*
  Illness load thresholds, version 2 (science audit stage 5; illness_hr_load_v1 stays for its parity tests).
  Same input columns as v1 plus load_hist float8[]: the measured daily loads (stress formula 4 scale, gated
  days absent) of the dates before the evaluated date, the same array on every row. A personal threshold
  replaces the fixed 1.5 / 2.0: mild = max(q90, 1.5), strong = max(q95, 2.0) of the history, so a load that
  is ordinary for this person is not "strong", and the thresholds are never lower than before. The quantile
  is the (n+1)q order-statistic estimate (Hyndman-Fan type 6): E[F(X_(k))] = k/(n+1) for any continuous
  distribution, so a shorter (thinned) history does not lower the threshold on average, unlike the type 7
  percentile_cont. It needs (n+1)*0.95 <= n, hence min_dates = 20; with fewer measured dates an ok load is
  'warmup' (no signal): a short history never adds a signal (rule 7). Each row brings the history before its
  own date. Activity context: 'high' when a valid comparison (value and base > 0) is above 1.25x, 'normal'
  only when both steps and calories are valid and not above, otherwise 'unknown' (a late calories sync
  cannot turn a day into a prodrome day). Output: v1 columns plus mild_threshold, strong_threshold.
*/
with params as (
    select 20 as min_dates, 1.5::float8 as mild_floor, 2.0::float8 as strong_floor
), hist as (
    select i.day, h.v, row_number() over (partition by i.day order by h.v) as k,
           count(*) over (partition by i.day) as n
    from {{ inputs }} i
    cross join lateral unnest(i.load_hist) as h(v)
    where h.v >= 0 and h.v < 'Infinity'::float8
), quant as (
    -- type 6: position h = (n + 1) q, linear between the order statistics floor(h) and floor(h) + 1
    select q.day, q.level, q.n,
           max(v) filter (where k = floor(q.pos)) + (q.pos - floor(q.pos))
             * (coalesce(max(v) filter (where k = floor(q.pos) + 1), max(v) filter (where k = floor(q.pos)))
                - max(v) filter (where k = floor(q.pos))) as value
    from (select distinct day, n, l.level, (n + 1) * l.level as pos
          from hist cross join (values (0.90::float8), (0.95)) l(level)) q
    join hist h on h.day = q.day
    group by q.day, q.level, q.n, q.pos
), thresholds as (
    select i.day,
           case when coalesce(q90.n, 0) >= p.min_dates then greatest(q90.value, p.mild_floor) end as mild_threshold,
           case when coalesce(q95.n, 0) >= p.min_dates then greatest(q95.value, p.strong_floor) end as strong_threshold
    from (select distinct day from {{ inputs }}) i
    cross join params p
    left join quant q90 on q90.day = i.day and q90.level = 0.90
    left join quant q95 on q95.day = i.day and q95.level = 0.95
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
    select r.*, case when r.load_state <> 'ok' then 'unknown'
                     when (r.steps is not null and r.steps_base > 0 and r.steps > r.steps_base * 1.25)
                       or (r.cal is not null and r.cal_base > 0 and r.cal > r.cal_base * 1.25) then 'high'
                     when r.steps is not null and r.steps_base > 0 and r.cal is not null and r.cal_base > 0 then 'normal'
                     else 'unknown' end as context
    from rows r
) d
{% endmacro %}
