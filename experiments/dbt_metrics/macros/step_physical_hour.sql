{% macro step_physical_hour(hour, utc_offset) %}
coalesce('utc '||substring({{ hour }},1,10)||' '||to_char({{ step_instant(hour ~ "||':00 '||" ~ utc_offset) }},'YYYY-MM-DD HH24:MI'),
         'wall '||{{ hour }}||' '||{{ utc_offset }})
{% endmacro %}
