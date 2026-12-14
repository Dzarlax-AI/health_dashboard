{% macro mcp_period_compare_v2(points, is_sum) %}
with grp as (
  select g.grp, count(p.q) as n, count(distinct p.d) filter (where p.q is not null) as days,
         min(p.q) as lo, max(p.q) as hi,
         sum(p.q order by p.ord) as total
  from (values ('a'), ('b')) as g(grp)
  left join {{ points }} p on p.grp = g.grp
  group by g.grp
), v as (
  -- An empty period has no value, min, max or average: NULL, never 0.
  -- A measured 0 stays 0.
  select grp, n, days, lo, hi,
         case when n = 0 then null when {{ is_sum }} then total::float8 else total / n end as value,
         case when n = 0 then null else total / n end as avg_per_day
  from grp
)
select a.n as a_n, a.value as a_value, a.lo as a_min, a.hi as a_max, a.days as a_days, a.avg_per_day as a_avg_per_day,
       b.n as b_n, b.value as b_value, b.lo as b_min, b.hi as b_max, b.days as b_days, b.avg_per_day as b_avg_per_day,
       case when a.n > 0 and b.n > 0 and a.avg_per_day <> 0 then (b.avg_per_day - a.avg_per_day) / a.avg_per_day * 100 end as change_pct
from v a
join v b on b.grp = 'b'
where a.grp = 'a'
{% endmacro %}
