{{ config(enabled=var('readiness_score_v5_cases', false), materialized='table') }}

-- Fixture-only: readiness_score_v5 over the golden inputs of scripts/test_readiness_score_v5.py.
-- The extra v4-shaped columns (hrv_provisional, hrv_samples) are passed on purpose: formula 5 ignores them.
{% set captures %}(
    select i.case_name as case_id, ''::text as profile, i.input->>'target_date' as target_date,
           i.input->>'reader' as reader, true as captured,
           i.input->'night_hr' as night_hr, i.input->'night_hrv' as night_hrv,
           i.input->>'night_hrv_quality' as night_hrv_quality,
           (select array_agg(x::float8 order by o) from jsonb_array_elements_text(i.input->'sleep') with ordinality t(x,o)) as sleep,
           (i.input->>'sleep_present')::boolean as sleep_present,
           (i.input->>'low_sleep_quality')::boolean as low_sleep_quality,
           i.input->>'illness' as illness, i.input->>'headline' as headline,
           (i.input->>'hrv_provisional')::boolean as hrv_provisional, (i.input->>'hrv_samples')::int as hrv_samples
    from {{ source('source_data','readiness_v5_inputs') }} i
){% endset %}
{{ readiness_score_v5(captures) }}
