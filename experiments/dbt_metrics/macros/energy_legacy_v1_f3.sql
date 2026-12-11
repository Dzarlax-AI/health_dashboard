{% macro energy_legacy_v1_f3(inputs) %}
-- Daily fallback Energy (energy_legacy), formula 3 (science audit stage 6). Inputs are formula 2's.
--  * Availability no longer needs 9 days of daily HRV, RHR and sleep arrays (stage 5 deferral):
--    the HRV and heart-rate terms are the night-series z inputs, and an absent night z only
--    removes its component (S4-6). The bank is available when the morning basis exists: a
--    positive readiness and a measured last night.
--  * D-14: the verdict is judged on the morning capacity (readiness), not on readiness minus the
--    day's drain so far, which fell through the day with the activity of a partial day.
--  * D-15: a high HRV no longer grants push_hard; no push_hard is issued. The `acwr_spike` reason
--    (strain >= 80 meant 80 % of a usual day, not a spike; ACWR is not supported) is gone.
-- strain, stress and current are still reported as the day's progress.
with inputs as (
  select i.*, i.rhr_base_in as rhr_base,
         case when coalesce(readiness,0)<=0 or coalesce(sleep[1],0)<=0 then 'unavailable' else 'available' end as state,
         i.hrv_z_in as hrv_z,
         i.rhr_z_in as rhr_z
  from {{ inputs }} i
), loads as (
  select *,floor(0.5+100*least(1,greatest(0,
           0.5*case when usual_steps>1 then steps/usual_steps else 0 end+
           0.5*case when usual_kcal>1 then kcal/usual_kcal else 0 end)))::int as strain,
         floor(0.5+100*least(1,(greatest(0,rhr_z)+greatest(0,-hrv_z))/2))::int as stress
  from inputs
), drain as (
  select *,strain*(1+0.5::float8*stress/100) as drain from loads
), balances as (
  select *,greatest(0,least(100,floor(readiness-drain+0.5)))::int as current,
          greatest(0,least(100,floor(drain+0.5)))::int as drained
  from drain
), verdicts as (
  select *,case when hrv_z<=-1 or readiness<=25 then 'rest'
                when hrv_z<=-0.5 or readiness<=45 then 'active_recovery'
                else 'moderate' end as verdict
  from balances
)
select profile,capture_id,state,rhr_base,
       case when state='available' then readiness end as capacity,
       case when state='available' then current end as current,
       case when state='available' then drained end as drained,
       case when state='available' then strain end as strain,
       case when state='available' then stress end as stress,
       case when state='available' then hrv_z end as hrv_z,
       case when state='available' then verdict end as verdict,
       case when state='available' then
          case when (verdict='rest' and hrv_z<=-1) or (verdict='active_recovery' and stress>=50) then 'high_stress'
               when verdict in ('rest','active_recovery') then 'low_capacity' else 'optimal' end end as reason
from verdicts
{% endmacro %}
