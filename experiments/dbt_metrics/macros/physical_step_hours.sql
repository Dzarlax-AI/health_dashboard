{% macro physical_step_hours(points, cached, ordered_steps=false) %}
select distinct on(physical_hour) hour,utc_offset,source,avg_val,min_val,max_val
from (select c.*,{{ step_physical_hour('c.hour','c.utc_offset') }} as physical_hour
      from ({{ step_source_candidates(points,cached, ordered_steps) }}) c) candidates
order by physical_hour,{{ step_source_order('source','avg_val') }},hour collate "C",utc_offset collate "C"
{% endmacro %}
