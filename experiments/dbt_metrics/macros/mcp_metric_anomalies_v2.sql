{% macro mcp_metric_anomalies_v2(points, sigma, start_day) %}
-- One daily observation per local day. Only earlier observations contribute
-- to each baseline. Mean and SD describe the requested period separately.
with days as materialized (
    select d::date as day, avg(q) as q from {{ points }}
    where q > '-Infinity'::float8 and q < 'Infinity'::float8
    group by d::date
), targets as (
    select day, q, avg(q) over () as period_mean, stddev_pop(q) over () as period_sd
    from days where day >= {{ start_day }}::date
), scored as (
    select t.*, b.n, b.med, (t.q-b.med)/nullif(b.spread,0) as z
    from targets t cross join lateral (
        with prior as (
            select q from days where day between t.day-30 and t.day-1
        ), center as (select percentile_cont(0.5) within group (order by q) as med from prior)
        select count(*) as n, max(med) as med,
               1.4826 * percentile_cont(0.5) within group (order by abs(q-med)) as spread
        from prior cross join center
    ) b
)
select day::text,q,period_mean,period_sd,n,med,
       case when n>=14 then z end as z,
       coalesce(n>=14 and abs(z)>={{ sigma }},false) as is_anomaly
from scored order by day
{% endmacro %}
