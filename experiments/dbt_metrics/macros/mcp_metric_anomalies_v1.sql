{% macro mcp_metric_anomalies_v1(points, sigma) %}
with pts as (
  select p.d, p.q, p.ord from {{ points }} p
), mom as (
  select count(*) as n, 0::float8 + coalesce(sum(q order by ord), 0::float8) as total from pts
), mean as (
  select n, total / n as mean from mom where n >= 3
), sq as (
  select m.n, m.mean, 0::float8 + sum((p.q - m.mean) * (p.q - m.mean) order by p.ord) as ss
  from mean m cross join pts p
  group by m.n, m.mean
), spread as (
  select n, mean, sqrt(ss / n) as stddev from sq
), scored as (
  select s.n, s.mean, s.stddev, p.d, p.q, p.ord,
         case when s.stddev > 0 then (p.q - s.mean) / s.stddev end as z
  from spread s cross join pts p
)
select n,
       (case when abs(mean * 100 - trunc(mean * 100)) >= 0.5 then trunc(mean * 100) + sign(mean * 100) else trunc(mean * 100) end) / 100 as mean_r,
       (case when abs(stddev * 100 - trunc(stddev * 100)) >= 0.5 then trunc(stddev * 100) + sign(stddev * 100) else trunc(stddev * 100) end) / 100 as stddev_r,
       d, q, ord,
       (case when abs(z * 100 - trunc(z * 100)) >= 0.5 then trunc(z * 100) + sign(z * 100) else trunc(z * 100) end) / 100 as z_r,
       coalesce(abs(z) >= {{ sigma }}, false) as is_anomaly,
       case when z < 0 then 'low' else 'high' end as kind
from scored
order by ord
{% endmacro %}
