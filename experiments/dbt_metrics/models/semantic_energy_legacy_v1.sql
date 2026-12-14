{{ config(materialized='ephemeral' if var('tenant_native_catalog', false) else 'view', enabled=var('energy_bank_shadow', false) or var('tenant_native_catalog', false), post_hook='alter view {{ this }} set (security_invoker=true)') }}

{% if var('tenant_native_catalog', false) %}
-- Four receipt formulas: 1 (daily arrays, baselines computed in the macro), 2 (night-series z as inputs)
-- 3 (night basis, morning verdict) and 4 (no standalone HRV gates).
-- Each keeps its own evaluator; the shadow capture relation (energy_capture.legacy) is formula 1 only.
with selected_f1 as (
    select current_user::text as profile,j.decision_key||':'||j.input_hash as capture_id,i.*
    from {{ source('source_data','hdbt_decision_inputs') }} j
    cross join lateral jsonb_to_record(j.inputs) i(readiness int,headline text,sleep float8[],hrv float8[],rhr float8[],
        steps float8,usual_steps float8,kcal float8,usual_kcal float8)
    where j.metric='energy_legacy' and j.formula_version=1
      and j.inputs ?& array['readiness','headline','sleep','hrv','rhr','steps','usual_steps','kcal','usual_kcal']
), selected_f2 as (
    select current_user::text as profile,j.decision_key||':'||j.input_hash as capture_id,i.*
    from {{ source('source_data','hdbt_decision_inputs') }} j
    cross join lateral jsonb_to_record(j.inputs) i(readiness int,headline text,sleep float8[],hrv float8[],rhr float8[],
        steps float8,usual_steps float8,kcal float8,usual_kcal float8,
        hrv_z_in float8,rhr_z_in float8,rhr_base_in float8)
    where j.metric='energy_legacy' and j.formula_version=2
      and j.inputs ?& array['readiness','headline','sleep','hrv','rhr','steps','usual_steps','kcal','usual_kcal','hrv_z_in','rhr_z_in','rhr_base_in']
), selected_f3 as (
    select current_user::text as profile,j.decision_key||':'||j.input_hash as capture_id,i.*
    from {{ source('source_data','hdbt_decision_inputs') }} j
    cross join lateral jsonb_to_record(j.inputs) i(readiness int,headline text,sleep float8[],hrv float8[],rhr float8[],
        steps float8,usual_steps float8,kcal float8,usual_kcal float8,
        hrv_z_in float8,rhr_z_in float8,rhr_base_in float8)
    where j.metric='energy_legacy' and j.formula_version=3
      and j.inputs ?& array['readiness','headline','sleep','hrv','rhr','steps','usual_steps','kcal','usual_kcal','hrv_z_in','rhr_z_in','rhr_base_in']), selected_f4 as (
    select current_user::text as profile,j.decision_key||':'||j.input_hash as capture_id,i.*
    from {{ source('source_data','hdbt_decision_inputs') }} j
    cross join lateral jsonb_to_record(j.inputs) i(readiness int,headline text,sleep float8[],hrv float8[],rhr float8[],
        steps float8,usual_steps float8,kcal float8,usual_kcal float8,
        hrv_z_in float8,rhr_z_in float8,rhr_base_in float8)
    where j.metric='energy_legacy' and j.formula_version=4
      and j.inputs ?& array['readiness','headline','sleep','hrv','rhr','steps','usual_steps','kcal','usual_kcal','hrv_z_in','rhr_z_in','rhr_base_in']
)
select profile,capture_id,state,capacity,current,drained,strain,stress,hrv_z,verdict,reason
from ({{ energy_legacy_v1_f1('selected_f1') }}) as legacy_f1
union all
select profile,capture_id,state,capacity,current,drained,strain,stress,hrv_z,verdict,reason
from ({{ energy_legacy_v1('selected_f2') }}) as legacy_f2
union all
select profile,capture_id,state,capacity,current,drained,strain,stress,hrv_z,verdict,reason
from ({{ energy_legacy_v1_f3('selected_f3') }}) as legacy_f3
union all
select profile,capture_id,state,capacity,current,drained,strain,stress,hrv_z,verdict,reason
from ({{ energy_legacy_v1_f4('selected_f4') }}) as legacy_f4
{% else %}
select profile,capture_id,state,capacity,current,drained,strain,stress,hrv_z,verdict,reason
from ({{ energy_legacy_v1_f1(source('energy_capture','legacy')) }}) as legacy
{% endif %}
