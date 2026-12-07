{% macro mcp_period_compare_v1(points, is_sum) %}
with grp as (
  select g.grp, count(p.q) as n, min(p.q) as lo, max(p.q) as hi,
         coalesce(0::float8 + sum(p.q order by p.ord), 0::float8) as total
  from (values ('a'), ('b')) as g(grp)
  left join {{ points }} p on p.grp = g.grp
  group by g.grp
), v as (
  select grp, n, coalesce(lo, 0::float8) as lo, coalesce(hi, 0::float8) as hi,
         case when n = 0 then 0::float8 when {{ is_sum }} then total else total / n end as value
  from grp
)
select a.n as a_n, a.value as a_value, a.lo as a_min, a.hi as a_max,
       b.n as b_n, b.value as b_value, b.lo as b_min, b.hi as b_max,
       case when a.value <> 0 then (b.value - a.value) / a.value * 100 end as change_pct
from v a
join v b on b.grp = 'b'
where a.grp = 'a'
{% endmacro %}
