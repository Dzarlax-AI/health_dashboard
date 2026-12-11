{% macro mcp_personal_records_v1(points) %}
-- The highest and the lowest daily value with the earliest date that reached each. Neutral names (science audit
-- stage 7, baselines F26): a high value is not better for every metric (resting heart rate, breathing, weight).
with pts as (
  select p.d, p.q, p.ord from {{ points }} p
), ext as (
  select max(q) as hv, min(q) as lv from pts
)
select e.hv as max_value,
       (array_agg(p.d order by p.ord) filter (where p.q = e.hv))[1] as max_date,
       e.lv as min_value,
       (array_agg(p.d order by p.ord) filter (where p.q = e.lv))[1] as min_date
from ext e
cross join pts p
group by e.hv, e.lv
{% endmacro %}
