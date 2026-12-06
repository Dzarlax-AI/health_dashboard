{# A JSON number as float8, or NULL when it is absent, not a number, or not
   representable. jsonb holds numbers far beyond float8 (1e400); a plain cast
   would fail the whole dbt build and stall every decision of the batch, so a
   malformed receipt must degrade to "no value" instead. #}
{% macro insight_json_float(expr) -%}
case when jsonb_typeof({{ expr }}) = 'number' and abs(({{ expr }} #>> '{}')::numeric) < 1e15
     then ({{ expr }} #>> '{}')::float8 end
{%- endmacro %}
