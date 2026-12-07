{% macro illness_stress_flags_v1(inputs) %}
select day, case when 'illness_signature' = any(flags)
                  and not (coalesce(temp_status, '') = 'ok' and coalesce(resp_status, '') = 'ok' and coalesce(hrv_status, '') = 'ok')
                 then array_remove(flags, 'illness_signature') else flags end as flags
from {{ inputs }}
{% endmacro %}
