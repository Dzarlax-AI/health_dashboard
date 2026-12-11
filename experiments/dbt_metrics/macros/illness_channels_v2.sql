{% macro illness_channels_v2(inputs) %}
/*
  Illness estimators, version 2 (science audit stage 5; illness_channels_v1 stays for its parity tests).
  Same input columns as v1 plus ch_night bool, ch_vals float8[], ch_dates text[]; same output columns.
    1. The unit of every baseline is the date. ch_vals/ch_dates (channel) and daily_vals/daily_dates (daily)
       hold at most one value per date (a second value of a date is folded into the date's median); n,
       the warm-up and the spread count dates, not points. Values <= 0 or non-finite are not measurements.
    2. Both estimators are median / (1.4826 * MAD) over the dates. The spread never drops below the
       channel floor (spread_floor below), so a zero MAD is a floored spread, not "insufficient". The z
       divides by a prediction spread, sd * sqrt(1 + pi/(2n)) * n/(n-0.8), so a short baseline does not
       give larger z than a long one (thinning test, rule 7).
    3. A baseline is usable only with fresh_min dates in the fresh_days days before the evaluated date
       (status 'stale' otherwise): after a break, the first days are compared with nothing old.
    4. The channel estimator (night series for pulse and HRV, the date medians of the channel for
       respiration and temperature) has priority: picked is the channel when its status is 'ok', the daily
       estimator only when the channel is not usable and the daily one is.
  Night rows (ch_night) take the z of the shared night baseline (ch_z, floors of health.BuildNightBaseline)
  divided by the same prediction-spread factor for ch_n nights; their ch_dates are the baseline nights and
  only feed the freshness rule.
*/
with params as (
    -- The constants of version 2, in one place.
    select 14 as fresh_days,      -- freshness window, days before the evaluated date
           3 as fresh_min,        -- dates the baseline needs inside it (see CALCULATION_UPDATES, stage 5)
           7 as channel_min,      -- dates of a channel baseline (D-7); wrist temperature: temp_min
           14 as temp_min,
           14 as daily_min        -- dates of the daily fallback baseline
), spread_floor(key, abs_floor, rel_floor) as (
    values ('resp', 0.5::float8, 0::float8), ('temp', 0.1, 0), ('spo2', 0.5, 0), ('sleep', 0.25, 0),
           ('rhr', 1.0, 0), ('hrv', 0, 0.05)
), raw_vals as (
    select i.day, i.key, 'channel'::text as src, v.val, v.dt
    from {{ inputs }} i
    cross join lateral unnest(i.ch_vals, i.ch_dates) as v(val, dt)
    where i.ch_present and not coalesce(i.ch_night, false)
    union all
    select i.day, i.key, 'daily'::text, v.val, v.dt
    from {{ inputs }} i
    cross join lateral unnest(i.daily_vals, i.daily_dates) as v(val, dt)
    where i.daily_present
), date_vals as (
    select day, key, src, dt::date as dt, percentile_cont(0.5) within group (order by val) as val
    from raw_vals
    where val > 0 and val < 'Infinity'::float8 and pg_input_is_valid(dt, 'date') and pg_input_is_valid(day, 'date')
      and dt::date < day::date
    group by day, key, src, dt::date
), centre as (
    select d.day, d.key, d.src, count(*) as n,
           count(*) filter (where d.dt >= d.day::date - p.fresh_days) as fresh,
           percentile_cont(0.5) within group (order by d.val) as median
    from date_vals d cross join params p
    group by d.day, d.key, d.src, p.fresh_days
), stats as (
    select c.day, c.key, c.src, c.n, c.fresh, c.median,
           greatest(percentile_cont(0.5) within group (order by abs(d.val - c.median)) * 1.4826,
                    coalesce(f.abs_floor, 0), coalesce(f.rel_floor, 0) * abs(c.median)) as sd
    from centre c
    join date_vals d on d.day = c.day and d.key = c.key and d.src = c.src
    left join spread_floor f on f.key = c.key
    group by c.day, c.key, c.src, c.n, c.fresh, c.median, f.abs_floor, f.rel_floor
), night_fresh as (
    select i.day, i.key, count(distinct v.dt) filter (
               where pg_input_is_valid(v.dt, 'date') and pg_input_is_valid(i.day, 'date')
                 and v.dt::date < i.day::date and v.dt::date >= i.day::date - p.fresh_days) as fresh
    from {{ inputs }} i
    cross join params p
    left join lateral unnest(i.ch_dates) as v(dt) on true
    where i.ch_present and coalesce(i.ch_night, false)
    group by i.day, i.key
), night as (
    select i.day, i.key, i.metric, i.unit, 'channel'::text as estimator,
           case when i.ch_ok then i.ch_today else 0 end as value,
           case when i.ch_ok then i.ch_median else 0 end as baseline,
           -- the shared night z over the same prediction spread as the dated estimators (ch_n nights)
           case when usable.ok then i.ch_z / (sqrt(1 + pi() / (2 * i.ch_n)) * i.ch_n / (i.ch_n - 0.8)) else 0 end as z_score,
           case when not usable.ok then case when i.ch_reason = 'cohort_warming' then 'warmup' else 'missing' end
                when coalesce(nf.fresh, 0) < p.fresh_min then 'stale'
                else 'ok' end as status,
           case when usable.ok and coalesce(nf.fresh, 0) < p.fresh_min then i.ch_method || ':stale'
                else i.ch_method end as method,
           case when i.ch_ok then i.ch_n else 0 end as n
    from {{ inputs }} i
    cross join params p
    left join night_fresh nf on nf.day = i.day and nf.key = i.key
    cross join lateral (select coalesce(i.ch_ok and i.ch_z > '-Infinity'::float8 and i.ch_z < 'Infinity'::float8
                                        and i.ch_n >= p.channel_min, false) as ok) usable
    where i.ch_present and coalesce(i.ch_night, false)
), dated as (
    select i.day, i.key, i.metric, i.unit, e.src as estimator, cur.value, s.n, s.fresh, s.median, s.sd,
           case e.src when 'channel' then case when i.key = 'temp' then p.temp_min else p.channel_min end
                      else p.daily_min end as min_n,
           p.fresh_min
    from {{ inputs }} i
    cross join params p
    cross join lateral (values ('channel', i.ch_present and not coalesce(i.ch_night, false)),
                               ('daily', i.daily_present)) as e(src, present)
    cross join lateral (select case when e.src = 'channel' then case when i.ch_ok then i.ch_today end
                                    else i.daily_value end as raw) r
    cross join lateral (select case when r.raw > 0 and r.raw < 'Infinity'::float8 then r.raw end as value) cur
    left join stats s on s.day = i.day and s.key = i.key and s.src = e.src
    where e.present
), dated_out as (
    select d.day, d.key, d.metric, d.unit, d.estimator,
           coalesce(d.value, 0) as value,
           case when base.ok then d.median else 0 end as baseline,
           -- z against a prediction spread: sd * sqrt(1 + pi/(2n)) adds the sampling variance of the median,
           -- n/(n-0.8) is the small-sample correction of the MAD (Croux & Rousseeuw 1992). Without them a
           -- baseline of fewer dates gives larger z on average, so thinning would raise alarms (rule 7).
           case when base.ok and d.value is not null
                then (d.value - d.median) / (d.sd * sqrt(1 + pi() / (2 * d.n)) * d.n / (d.n - 0.8)) else 0 end as z_score,
           case when d.value is null then 'missing'
                when not base.ok then case when coalesce(d.n, 0) > 0 then 'warmup' else 'missing' end
                when d.fresh < d.fresh_min then 'stale'
                else 'ok' end as status,
           case when d.estimator = 'channel' then 'personal_baseline_date_mad'
                when base.ok and i.daily_source = 'metric_points' then 'metric_points_current:daily_median_mad'
                else 'daily_median_mad' end as method,
           case when d.value is null then 0 else coalesce(d.n, 0) end as n
    from dated d
    join {{ inputs }} i on i.day = d.day and i.key = d.key
    cross join lateral (select coalesce(d.n >= d.min_n and d.sd > 0 and d.sd < 'Infinity'::float8, false) as ok) base
), candidates as (
    select c.*, case c.status when 'ok' then 4 when 'warmup' then 3 when 'stale' then 2 when 'missing' then 1 else 0 end as rank
    from (select * from night union all select * from dated_out) c
), chosen as (
    select coalesce(c.day, d.day) as day, coalesce(c.key, d.key) as key,
           case when c.day is null then 'daily' when d.day is null then 'channel'
                when c.status = 'ok' then 'channel'
                when d.status = 'ok' then 'daily'
                when d.rank > c.rank then 'daily'
                else 'channel' end as estimator
    from (select * from candidates where estimator = 'channel') c
    full join (select * from candidates where estimator = 'daily') d on d.day = c.day and d.key = c.key
), picked as (
    select c.day, c.key, c.metric, c.unit, 'picked'::text as estimator, c.value, c.baseline, c.z_score, c.status,
           case when c.estimator = 'daily' and i.daily_suffix is not null then c.method || ':' || i.daily_suffix
                else c.method end as method, c.n
    from chosen
    join candidates c on c.day = chosen.day and c.key = chosen.key and c.estimator = chosen.estimator
    join {{ inputs }} i on i.day = c.day and i.key = c.key
)
select day, key, estimator, metric, unit, value, baseline, z_score, status, method, n from candidates
union all
select day, key, estimator, metric, unit, value, baseline, z_score, status, method, n from picked
{% endmacro %}
