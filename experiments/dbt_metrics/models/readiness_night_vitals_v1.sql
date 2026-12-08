{{ config(enabled=var('semantic_shadow', false) or var('tenant_native_catalog', false), materialized='ephemeral' if var('tenant_native_catalog', false) else 'view', post_hook="alter view {{ this }} set (security_invoker = true)") }}

-- Night window, night heart rate and night HRV per wake date (readiness v5, plan 3.1-3.4).
-- The calculation is the macro; the HRV eligibility rules come from semantic_hrv_observation_v1.
{{ readiness_night_vitals_v1(source('source_data','completed_night_sleep'), source('source_data','completed_sleep_episode'), source('source_data','metric_points'), ref('semantic_hrv_observation_v1'), source('source_data','source_epochs')) }}
