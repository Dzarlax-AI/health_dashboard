{% macro illness_channels_v1(inputs) %}
with daily_stats as (
    select i.day, i.key, count(*) as n, avg(v.val) as mean, stddev_pop(v.val) as sd,
           max(v.dt collate "C") as newest
    from {{ inputs }} i
    cross join lateral unnest(i.daily_vals, i.daily_dates) as v(val, dt)
    where i.daily_present and v.val > 0 and v.val < 'Infinity'::float8
    group by i.day, i.key
), channel as (
    select i.day, i.key, i.metric, i.unit, 'channel'::text as estimator,
           case when i.ch_ok then i.ch_today else 0 end as value,
           case when i.ch_ok then i.ch_median else 0 end as baseline,
           case when usable.ok then (i.ch_today - i.ch_median) / i.ch_mad_sd else 0 end as z_score,
           case when not usable.ok then 'missing'
                when i.ch_state = 'warmup' then case when i.ch_age_ns > 1209600000000000 then 'stale' else 'warmup' end
                else 'ok' end as status,
           'personal_baseline_mad'::text as method,
           case when i.ch_ok then i.ch_n else 0 end as n
    from {{ inputs }} i
    cross join lateral (select coalesce(i.ch_ok and i.ch_mad_sd > 0 and i.ch_mad_sd < 'Infinity'::float8, false) as ok) usable
    where i.ch_present
), daily as (
    select i.day, i.key, i.metric, i.unit, 'daily'::text as estimator,
           coalesce(cur.value, 0) as value,
           case when base.ok then s.mean else 0 end as baseline,
           case when base.ok then (cur.value - s.mean) / s.sd else 0 end as z_score,
           case when cur.value is null then 'missing'
                when not base.ok then case when coalesce(s.n, 0) > 0 then 'warmup' else 'missing' end
                when pg_input_is_valid(i.day, 'date') and pg_input_is_valid(s.newest, 'date')
                     and i.day::date - s.newest::date <= 14 then 'ok'
                else 'stale' end as status,
           case when base.ok and i.daily_source = 'metric_points' then 'metric_points_current:daily_scores_mean_std'
                else 'daily_scores_mean_std' end as method,
           case when cur.value is null then 0 else coalesce(s.n, 0) end as n
    from {{ inputs }} i
    left join daily_stats s on s.day = i.day and s.key = i.key
    cross join lateral (select case when i.daily_value > '-Infinity'::float8 and i.daily_value < 'Infinity'::float8
                                    then i.daily_value end as value) cur
    cross join lateral (select coalesce(cur.value is not null and s.n >= 7 and s.sd > 0, false) as ok) base
    where i.daily_present
), candidates as (
    select c.*, case c.status when 'ok' then 4 when 'warmup' then 3 when 'stale' then 2 when 'missing' then 1 else 0 end as rank
    from (select * from channel union all select * from daily) c
), chosen as (
    select coalesce(c.day, d.day) as day, coalesce(c.key, d.key) as key,
           case when c.day is null then 'daily' when d.day is null then 'channel'
                when d.rank > c.rank then 'daily' when c.rank > d.rank then 'channel'
                when d.rank = 4 and d.n > c.n then 'daily' else 'channel' end as estimator
    from (select * from candidates where estimator = 'channel') c
    full join (select * from candidates where estimator = 'daily') d on d.day = c.day and d.key = c.key
), picked as (
    select c.day, c.key, c.metric, c.unit, 'picked'::text as estimator, c.value, c.baseline, c.z_score, c.status,
           case when c.estimator = 'daily' and i.daily_suffix is not null then
                    case when c.key = 'rhr' and c.method like '%metric_points%' then c.method || ':' || i.daily_suffix
                         else 'daily_scores_mean_std:' || i.daily_suffix end
                else c.method end as method, c.n
    from chosen
    join candidates c on c.day = chosen.day and c.key = chosen.key and c.estimator = chosen.estimator
    join {{ inputs }} i on i.day = c.day and i.key = c.key
)
select day, key, estimator, metric, unit, value, baseline, z_score, status, method, n from candidates
union all
select day, key, estimator, metric, unit, value, baseline, z_score, status, method, n from picked
{% endmacro %}
