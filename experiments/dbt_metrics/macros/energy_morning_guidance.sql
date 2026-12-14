{% macro energy_morning_guidance(bands) %}
-- Retain the calibrated morning scale and all existing safety overrides.
with morning as (
    select profile,capture_id,mode,latest_days,compatible_days,used_days,
           null::float8 as hrv_z,morning_capacity,thresholds,flags,confidence,pattern
    from {{ bands }}
)
select * from ({{ energy_guidance_v2('morning') }}) as guidance
{% endmacro %}
