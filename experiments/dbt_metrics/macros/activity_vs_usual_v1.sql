{% macro activity_vs_usual_v1(inputs) %}
{# "Percent of usual" for a daily-total series (steps). Inputs: date (text, one row per day), qty (float8).
   Non-finite qty are ignored. The newest day is the current value (the latest value with its own date, not
   necessarily today); the baseline is the mean of up to 30 days before it. Needs at least 8 days and a
   baseline > 0, otherwise pct_of_usual/progress_pct/baseline_avg are NULL. pct_of_usual = max(0, round(current
   / baseline * 100)) with half-up rounding; progress_pct = min(100, pct_of_usual) is the gauge fill. Always one row. #}
with finite as (
    select i.date,i.qty from {{ inputs }} i
    where i.qty is not null and i.qty<>'NaN'::float8 and i.qty<>'Infinity'::float8 and i.qty<>'-Infinity'::float8
), ranked as (
    select date,qty,row_number() over (order by date desc) as rn from finite
), base as (
    select count(*)::int as points,
           max(qty) filter (where rn=1) as value,
           max(date) filter (where rn=1) as date,
           avg(qty) filter (where rn between 2 and 31) as baseline_avg,
           (count(*) filter (where rn between 2 and 31))::int as baseline_days
    from ranked
), scored as (
    select *,
           case when points>=8 and baseline_avg>0
                then greatest(0,floor(value/baseline_avg*100+0.5))::int end as pct_of_usual
    from base
)
select points,value,date,
       case when pct_of_usual is not null then baseline_avg end as baseline_avg,
       case when pct_of_usual is not null then baseline_days end as baseline_days,
       pct_of_usual,
       least(100,pct_of_usual) as progress_pct
from scored
{% endmacro %}
