{% macro illness_hr_load_v1(inputs) %}
select day, load_state as status,
       case when load_state = 'ok' then load_value else 0 end as value,
       context as activity_context,
       load_state = 'ok' and load_value >= 2.0 and context = 'normal' as strong_normal,
       (count(*) filter (where load_state = 'ok' and load_value >= 2.0 and context = 'normal') over ())::int as autonomic_days
from (
    select i.*, case when i.load_state <> 'ok' or (i.steps is null and i.cal is null) then 'unknown'
                     when (i.steps is not null and i.steps_base > 0 and i.steps > i.steps_base * 1.25)
                       or (i.cal is not null and i.cal_base > 0 and i.cal > i.cal_base * 1.25) then 'high'
                     else 'normal' end as context
    from {{ inputs }} i
) d
{% endmacro %}
