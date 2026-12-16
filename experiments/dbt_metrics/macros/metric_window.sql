{% macro metric_window(samples) %}
with recorded as (
 {{ samples }}
), distribution as (
 select percentile_cont(.25) within group(order by v) as low,
        percentile_cont(.75) within group(order by v) as high
 from recorded
 having count(*) >= 14 and min(age) <= 7
), paired as (
 select avg(a.v) as recent, avg(b.v) as previous, count(*) as n
 from recorded a join recorded b on b.age = a.age + 7
 where a.age between 1 and 7
 having count(*) >= 5
)
select low, high, recent, previous, n
from (select 1) anchor left join distribution on true left join paired on true
{% endmacro %}
