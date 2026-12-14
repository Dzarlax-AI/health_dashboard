{% macro today_metric_captures_v1(family=none) %}
{% set native = var('tenant_native_catalog', false) %}
{% set family_key = 'weekly_inputs_v2' if family == 'weekly' else (family ~ '_inputs_v1') %}
{% if not native %}
select profile,{% if var('decision_journal_replay',false) %}to_jsonb(capture){% else %}capture{% endif %} as capture,inputs
from {{ source('briefing_pilot','captured_inputs') }}
{% endif %}
{% if native or var('decision_journal_replay',false) %}
{% if not native %}union all{% endif %}
select current_user::text as profile,
    to_jsonb({% if family == 'stress' %}'stress:'||decision_key||':'{% else %}'briefing:'{% endif %}||input_hash) as capture,
    {% if family == 'trend' %}jsonb_build_object('raw',coalesce(inputs->'trend_inputs_v2',inputs->'trend_inputs_v1'))
    {% elif family == 'weekly' %}jsonb_build_object('raw',inputs->'{{ family_key }}'){% elif family == 'stress' %}inputs || jsonb_build_object('stress_capture_v1',true,'stress_formula_version',formula_version){% else %}inputs{% endif %} as inputs
from {{ source('source_data','hdbt_decision_inputs') }}
{% if family == 'stress' %}
where metric='stress_signals' and formula_version in (1,2,3,4)
  and inputs ?& array['hour_z','z_threshold','temp','resp','drop','rhr','day_hr']
{% else %}
where metric='today_briefing'
{% if family == 'trend' %}
  and ((formula_version in (3,4) and jsonb_typeof(inputs->'trend_inputs_v1')='object')
       or jsonb_typeof(inputs->'trend_inputs_v2')='object')
{% else %}
  and formula_version in (3,4)
{% if family == 'weekly' %}and jsonb_typeof(inputs->'{{ family_key }}')='object'{% endif %}
{% endif %}
{% endif %}
{% endif %}
{% endmacro %}
