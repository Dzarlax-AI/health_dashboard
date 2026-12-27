{% macro activity_vs_usual_v1(inputs) %}
{# "Percent of usual" for a daily-total series (steps). Inputs: date (text, one row per day), qty (float8).
   Non-finite qty are ignored. The newest day is the current value (the latest value with its own date, not
   necessarily today). Usual is the rule of grid_daily_baselines_v1: the median of the totals of the 28
   calendar days before it (a measured zero counts: by an early hour it is a real total), here with at least 10 of them, otherwise pct_of_usual/progress_pct/baseline_avg
   are NULL. For a finished day it is grid_daily_baselines.usual_steps_median; for today the totals are cut at
   the same hour. The column keeps the released name baseline_avg. pct_of_usual = max(0, round(current / usual
   * 100)) with half-up rounding; progress_pct = min(100, pct_of_usual) is the gauge fill. Always one row. #}
with finite as (
    select i.date,i.qty from {{ inputs }} i
    where i.qty is not null and i.qty<>'NaN'::float8 and i.qty<>'Infinity'::float8 and i.qty<>'-Infinity'::float8
), newest as (
    select count(*)::int as points,max(date) as date,(array_agg(qty order by date desc))[1] as value from finite
), base as (
    select n.points,n.value,n.date,
           percentile_cont(0.5) within group (order by f.qty) as baseline_avg,count(f.qty)::int as baseline_days
    from newest n left join finite f on f.qty>=0 and f.date::date between n.date::date-28 and n.date::date-1
    group by n.points,n.value,n.date
), scored as (
    select *,
           case when baseline_days>=10 and baseline_avg>0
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
