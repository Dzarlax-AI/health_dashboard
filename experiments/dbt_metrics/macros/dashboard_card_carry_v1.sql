{% macro dashboard_card_carry_v1(inputs) %}
{# Dashboard snapshot cards. Inputs: ord (int), metric, today (text), previous (text, may be NULL),
   measured (float8, NULL when today has no row), previous_value (float8, 0 when none),
   carry_date (text, the latest earlier day with a non-zero value, may be NULL) and carry_value
   (float8, that day's value, may be NULL).
   Product rule: a card without a value today shows its latest known value with that value's date,
   never 0 or an average. A measured zero counts as today's value only for step_count.
   Cards with no value at all are dropped. Output: ord, metric, value, prev, date (the date the value
   belongs to), carried. #}
with resolved as (
    select i.ord,i.metric,i.previous_value as prev,i.measured,i.today,i.carry_date,i.carry_value,
           (i.measured is not null and (i.measured<>0 or i.metric='step_count')) as has_today,
           (i.carry_date is not null and i.carry_value is not null and i.carry_value<>0) as can_carry
    from {{ inputs }} i
)
select ord,metric,
       case when has_today then measured else carry_value end as value,
       prev,
       case when has_today then today else carry_date end as date,
       (not has_today) as carried
from resolved
where has_today or can_carry
order by ord
{% endmacro %}
