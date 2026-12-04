{#- Diagnostics for the tenant aggregate worker's own checks. Not used by any model. -#}
{% macro hdbt_session_probe() %}
  {%- if execute -%}
    {%- set row = run_query("select current_setting('statement_timeout'), current_setting('lock_timeout'), current_setting('application_name'), current_setting('search_path')").rows[0] -%}
    {{ print("HDBT_PROBE " ~ tojson({"statement_timeout": row[0], "lock_timeout": row[1], "application_name": row[2], "search_path": row[3]})) }}
  {%- endif -%}
{% endmacro %}

{% macro hdbt_slow_probe(seconds) %}
  {%- if execute -%}
    {%- do run_query("select pg_sleep(" ~ (seconds | int) ~ ")") -%}
  {%- endif -%}
{% endmacro %}
