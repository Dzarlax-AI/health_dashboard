{% macro device_kind_v1(source) %}
coalesce((select reported.device_kind from metric_sources reported where reported.source_name = {{ source }} limit 1),
case when translate(lower({{ source }}), chr(160)||chr(8239)||chr(8201)||chr(8194)||chr(8195), '     ') ~ '(ringconn|oura|ultrahuman|\mring\M)' then 'ring'
     when translate(lower({{ source }}), chr(160)||chr(8239)||chr(8201)||chr(8194)||chr(8195), '     ') ~ '(watch|ultra)' then 'watch'
     when translate(lower({{ source }}), chr(160)||chr(8239)||chr(8201)||chr(8194)||chr(8195), '     ') ~ 'iphone' then 'phone'
     else 'other' end)
{% endmacro %}
