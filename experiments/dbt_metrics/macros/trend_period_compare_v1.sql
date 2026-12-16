{% macro trend_period_compare_v1(inputs, policy, points) %}
-- Compares the last `days` completed days with the previous equal period, per
-- metric. Inputs: one row (end_day date = the last completed day, days int,
-- sd_factor, min_share, min_days). Policy: one row per metric (metric, ord,
-- min_delta, good, adverse); good/adverse are 'above', 'below' or ''. Points:
-- (metric, d date, v) daily values; NULL is a missing day, a measured 0 stays 0.
-- Days after end_day (the unfinished today) never enter either period.
with params as (
    select end_day, days, sd_factor,
           greatest(min_days, ceil(days * min_share)::int) as need
    from ({{ inputs }}) i
), policy as ({{ policy }}),
pts as (
    -- One value per metric and day; repeated rows of a day are averaged.
    select p.metric, p.d, avg(p.v) as v
    from ({{ points }}) p
    where p.v is not null
    group by p.metric, p.d
), tagged as (
    select pts.metric, pts.v,
           case when pts.d between end_day - days + 1 and end_day then 'cur'
                when pts.d between end_day - 2 * days + 1 and end_day - days then 'prev' end as grp
    from pts cross join params
), agg as (
    select pol.metric, pol.ord, pol.min_delta, pol.good, pol.adverse,
           count(t.v) filter (where t.grp = 'cur') as cur_days,
           count(t.v) filter (where t.grp = 'prev') as prev_days,
           avg(t.v) filter (where t.grp = 'cur') as cur_mean,
           avg(t.v) filter (where t.grp = 'prev') as prev_mean,
           stddev_samp(t.v) filter (where t.grp = 'prev') as prev_sd
    from policy pol
    left join tagged t on t.metric = pol.metric and t.grp is not null
    group by pol.metric, pol.ord, pol.min_delta, pol.good, pol.adverse
), judged as (
    -- A change is noticeable when it reaches the metric's own minimum and
    -- sd_factor spreads of the previous period (the insight trend rule).
    select a.*, p.end_day, p.days, p.need,
           a.cur_mean - a.prev_mean as delta,
           greatest(coalesce(a.min_delta, 0), p.sd_factor * coalesce(a.prev_sd, 0)) as threshold,
           a.cur_days >= p.need and a.prev_days >= p.need as enough
    from agg a cross join params p
), classified as (
    select *,
           case
           when not enough then 'insufficient'
           when delta = 0 or abs(delta) < threshold then 'stable'
           when (delta > 0 and good = 'above') or (delta < 0 and good = 'below') then 'better'
           when (delta > 0 and adverse = 'above') or (delta < 0 and adverse = 'below') then 'worse'
           when delta > 0 then 'up'
           else 'down' end as status
    from judged
)
select metric,
       to_char(end_day - days + 1, 'YYYY-MM-DD') as cur_from,
       to_char(end_day, 'YYYY-MM-DD') as cur_to,
       to_char(end_day - 2 * days + 1, 'YYYY-MM-DD') as prev_from,
       to_char(end_day - days, 'YYYY-MM-DD') as prev_to,
       days, need, cur_days::int as cur_days, prev_days::int as prev_days,
       cur_mean, prev_mean,
       case when enough then delta end as delta,
       case when enough then threshold end as threshold,
       status,
       -- The most noticeable change first: the size of the change relative to
       -- its threshold, then the policy order. A zero threshold ranks first.
       case when status in ('better', 'worse', 'up', 'down') then
            row_number() over (
                partition by status in ('better', 'worse', 'up', 'down')
                order by abs(delta) / nullif(threshold, 0) desc nulls first, ord)
       end::int as rank
from classified
order by ord
{% endmacro %}
