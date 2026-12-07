{% macro mcp_weekly_summary_v1(points, is_sum) %}
with dated as (
  select case when left(p.d, 10) ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$' then
           case when left(p.d, 4) <> '0000' then
             case when SUBSTRING(p.d, 9, 2)::int <= extract(day from make_date(left(p.d, 4)::int, SUBSTRING(p.d, 6, 2)::int, 1) + interval '1 month' - interval '1 day')::int
               then make_date(left(p.d, 4)::int, SUBSTRING(p.d, 6, 2)::int, SUBSTRING(p.d, 9, 2)::int)
             end
           end
         end as dt, p.q, p.ord
  from {{ points }} p
), pts as (
  select dt, q, ord from dated where dt is not null
), wk as (
  select (extract(isoyear from dt)::int)::text || '-W' || lpad((extract(week from dt)::int)::text, 2, '0') as week,
         min(ord) as first_ord,
         count(*) as data_points,
         0::float8 + sum(q order by ord) as total
  from pts
  group by 1
), v as (
  select week, first_ord, data_points,
         case when {{ is_sum }} then total else total / data_points end as value
  from wk
)
select week, data_points,
       (case when abs(value * 100 - trunc(value * 100)) >= 0.5 then trunc(value * 100) + sign(value * 100) else trunc(value * 100) end) / 100 as value_r
from v
order by first_ord
{% endmacro %}
