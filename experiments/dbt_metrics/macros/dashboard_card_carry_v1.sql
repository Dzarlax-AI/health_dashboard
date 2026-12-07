{% macro dashboard_card_carry_v1(inputs) %}
{# Dashboard snapshot cards. Inputs: ord (int), metric, today (text), previous (text, may be NULL),
   measured (float8, NULL when today has no row), previous_value (float8, 0 when none). A resting heart
   rate or wrist temperature without a value today carries the previous day's value and that day's date.
   Cards with no value are dropped; a measured zero is kept only for step_count. Output: ord, metric, value,
   prev, date (the date the value belongs to), carried. #}
with resolved as (
    select i.ord,i.metric,i.previous_value as prev,
           coalesce(i.measured,0) as own,
           i.measured,
           (coalesce(i.measured,0)=0 and i.metric in ('resting_heart_rate','wrist_temperature') and i.previous_value<>0) as carried,
           i.today,i.previous,i.previous_value
    from {{ inputs }} i
), valued as (
    select *,case when carried then previous_value else own end as value,
           case when carried and previous is not null then previous else today end as date
    from resolved
)
select ord,metric,value,prev,date,carried from valued
where not (value=0 and (metric<>'step_count' or measured is null))
order by ord
{% endmacro %}
