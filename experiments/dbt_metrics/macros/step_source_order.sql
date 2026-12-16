{% macro step_source_order(source, value) %}
({{ value }} > 0) desc nulls last,
case ({{ device_kind_v1(source) }}) when 'watch' then 1 when 'phone' then 2 else 3 end,
{{ value }} desc nulls last, {{ source }} collate "C" asc nulls last
{% endmacro %}
