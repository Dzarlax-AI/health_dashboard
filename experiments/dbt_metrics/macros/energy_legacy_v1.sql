{% macro energy_legacy_v1(inputs) %}
-- hrv_z, rhr_z and rhr_base are the night-series z of the wake date (S4-3: baseline of the nights D-29..D-7
-- of the same cohort, mean/SD, spread floors). They are NULL when the night or its baseline is absent (S4-6):
-- greatest() below ignores a NULL z, so an absent component adds nothing to the stress, and a NULL hrv_z
-- never satisfies a verdict comparison, so the bank alone decides the verdict.
with inputs as (
  select i.*, i.rhr_base_in as rhr_base, case when coalesce(cardinality(hrv),0)<9 or coalesce(cardinality(sleep),0)<9 or readiness<=0 or sleep[1]<=0 then 'unavailable'
                   when coalesce(cardinality(rhr),0)=0 then 'unavailable' else 'available' end as state,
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
  select *,case when hrv_z<=-1 or current<=25 then 'rest'
                when hrv_z<=-0.5 or current<=45 then 'active_recovery'
                when hrv_z>=0.5 and current>=60 then
                  case when headline='stress' then 'active_recovery' else 'push_hard' end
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
          case when verdict='push_hard' then 'full_capacity'
               when (verdict='rest' and hrv_z<=-1) or (verdict='active_recovery' and stress>=50) then 'high_stress'
               when verdict='active_recovery' and strain>=80 then 'acwr_spike'
               when verdict in ('rest','active_recovery') then 'low_capacity' else 'optimal' end end as reason
from verdicts
{% endmacro %}
