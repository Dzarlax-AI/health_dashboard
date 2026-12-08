{{ config(enabled=var('semantic_shadow', false) or var('tenant_native_catalog', false), materialized='ephemeral' if var('tenant_native_catalog', false) else 'view', post_hook="alter view {{ this }} set (security_invoker = true)") }}

-- Night window, night heart rate and night HRV per wake date (readiness v5, plan 3.1-3.4).
-- The calculation is the macro; the HRV eligibility rules come from semantic_hrv_observation_v1.
-- Formula 5 also counts a live observation of the live JSON metrics contract whose only defect is the missing
-- method (the macro documents the rule). That needs live_contract_receipt: the receipt reader provides it; a
-- hrv_point shadow input provides it only when it carries the column (var hrv_point_live_contract), else false.
{% set hrv_observations = ref('semantic_hrv_observation_v1') if var('hrv_receipt_inputs', false) or var('tenant_native_catalog', false) or var('hrv_point_live_contract', false)
   else "(select o.*, false as live_contract_receipt from " ~ ref('semantic_hrv_observation_v1') ~ " o)" %}
{{ readiness_night_vitals_v1(source('source_data','completed_night_sleep'), source('source_data','completed_sleep_episode'), source('source_data','metric_points'), hrv_observations, source('source_data','source_epochs')) }}
