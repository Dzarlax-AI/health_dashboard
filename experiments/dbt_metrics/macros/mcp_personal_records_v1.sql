{% macro mcp_personal_records_v1(points) %}
with pts as (
  select p.d, p.q, p.ord from {{ points }} p
), ext as (
  select max(q) as bv, min(q) as wv from pts
)
select e.bv as best_value,
       (array_agg(p.d order by p.ord) filter (where p.q = e.bv))[1] as best_date,
       e.wv as worst_value,
       (array_agg(p.d order by p.ord) filter (where p.q = e.wv))[1] as worst_date
from ext e
cross join pts p
group by e.bv, e.wv
{% endmacro %}
