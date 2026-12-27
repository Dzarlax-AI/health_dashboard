{% macro daily_source_value(value, merged) %}
case when min(metric_name) in ('resting_heart_rate','heart_rate_variability','respiratory_rate','blood_oxygen_saturation','oxygen_saturation')
     then (array_agg({{ value }} order by case ({{ device_kind_v1('source') }}) when 'watch' then 0 when 'ring' then 1 else 2 end,
                     source collate "C") filter (where avg_val is not null))[1]::real
     else {{ merged }} end
{% endmacro %}
