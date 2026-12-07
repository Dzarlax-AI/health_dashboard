{% macro readiness_band_v1(score) %}
case when {{ score }}>=80 then 'optimal' when {{ score }}>=50 then 'fair' else 'low' end
{% endmacro %}
