{% macro energy_legacy_v1_f4(inputs) %}
-- Keep the measured strain, stress and drain. HRV no longer overrides readiness.
select profile,capture_id,state,rhr_base,capacity,current,drained,strain,stress,hrv_z,
       case when capacity<=25 then 'rest' when capacity<=45 then 'active_recovery'
            when capacity is not null then 'moderate' end as verdict,
       case when capacity<=45 then 'low_capacity' when capacity is not null then 'optimal' end as reason
from ({{ energy_legacy_v1_f3(inputs) }}) as progress
{% endmacro %}
