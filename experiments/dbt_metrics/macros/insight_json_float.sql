{# A JSON number as float8, or NULL when it is absent, not a number, or not
   representable. jsonb holds numbers far beyond float8 (1e400) and far below
   it (1e-400, which underflows); a plain cast would fail the whole dbt build
   and stall every decision of the batch, so a malformed receipt must degrade to
   "no value" instead. Nonzero magnitudes outside [1e-300, 1e15) are rejected. #}
{% macro insight_json_float(expr) -%}
{#- PostgreSQL does not guarantee AND operand order, so the numeric cast sits
    in a branch that only runs for a JSON number. -#}
case when jsonb_typeof({{ expr }}) = 'number'
     then case when ({{ expr }} #>> '{}')::numeric = 0
                    or abs(({{ expr }} #>> '{}')::numeric) between 1e-300 and 1e15
               then ({{ expr }} #>> '{}')::float8 end
end
{%- endmacro %}
