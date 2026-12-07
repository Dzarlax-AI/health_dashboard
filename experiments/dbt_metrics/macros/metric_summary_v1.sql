{% macro metric_summary_v1(inputs) %}
{# Summary of a bucketed series. Inputs: grp (text; '' = the whole series, otherwise a source name),
   ord (int, ascending bucket order), date (text), qty (float8). Non-finite qty are ignored. Per group:
   points, avg (unweighted mean of bucket values), min, max, sum, last (newest bucket), plus first_value,
   first_date, last_date and delta (last - first) for window change cards; has_change is true from 2 points. #}
with finite as (
    select i.* from {{ inputs }} i
    where i.qty is not null and i.qty<>'NaN'::float8 and i.qty<>'Infinity'::float8 and i.qty<>'-Infinity'::float8
), ranked as (
    select *,row_number() over (partition by grp order by ord) as rn_first,
             row_number() over (partition by grp order by ord desc) as rn_last
    from finite
)
select grp,
       count(*)::int as points,
       avg(qty) as avg,
       min(qty) as min,
       max(qty) as max,
       sum(qty) as sum,
       max(qty) filter (where rn_last=1) as last,
       max(qty) filter (where rn_first=1) as first_value,
       max(date) filter (where rn_first=1) as first_date,
       max(date) filter (where rn_last=1) as last_date,
       max(qty) filter (where rn_last=1)-max(qty) filter (where rn_first=1) as delta,
       count(*)>=2 as has_change
from ranked
group by grp
{% endmacro %}
