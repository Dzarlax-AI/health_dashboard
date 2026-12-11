{% macro energy_guidance_v2(bands) %}
-- Energy verdict, formula 2 (science audit D-14, D-15), with bands formula 2.
-- morning_capacity is the bank after the night and before the day's drain: the morning advice is
-- judged once on it; what is left of the bank during the day is progress, not a reason for a
-- different verdict. hrv_z is the night-series HRV z (NULL when the night or its baseline is
-- absent; a NULL never satisfies a comparison, so the bank alone decides). D-15: a high HRV no
-- longer grants `push_hard` (the cited protocols do not support a one-night rule), and the bank
-- alone does not justify it either, so this formula issues no push_hard until the stand; the
-- low-HRV gates stay one-night. Flag overrides and illness caps are formula 1's.
with basic as (
  select *,case when hrv_z<=-1 or morning_capacity<=trunc(thresholds[1]) then 'rest'
              when hrv_z<=-0.5 or morning_capacity<=trunc(thresholds[2]) then 'active_recovery'
              else 'moderate' end as basic_verdict
  from {{ bands }}
), stress as (
  select *,case when 'illness_signature'=any(flags) then 'rest'
               when 'recovery_debt'=any(flags) and basic_verdict='moderate' then 'active_recovery'
               else basic_verdict end as stress_verdict,
           case when 'illness_signature'=any(flags) then 'illness_signature'
               when 'recovery_debt'=any(flags) and basic_verdict='moderate' then 'recovery_debt'
               when basic_verdict='moderate' then 'optimal'
               when basic_verdict='rest' and hrv_z<=-1 then 'high_stress' else 'low_capacity' end as stress_reason
  from basic
), safety as (
  select *,case when confidence='high' and stress_verdict<>'rest' then 'illness_suspicion_high'
               when confidence='moderate' and stress_verdict='moderate' then
                 case when pattern='autonomic_prodrome' then 'autonomic_prodrome_moderate' else 'illness_suspicion_moderate' end
               end as cap_reason
  from stress
)
select profile,capture_id,mode,latest_days,compatible_days,used_days,trunc(thresholds[1])::int as rest,
       trunc(thresholds[2])::int as recovery,trunc(thresholds[3])::int as push,
       case when cap_reason='illness_suspicion_high' then 'rest' when cap_reason is not null then 'active_recovery'
            else stress_verdict end as verdict,coalesce(cap_reason,stress_reason) as reason,
       cap_reason is null and stress_reason not in ('illness_signature','recovery_debt')
            and 'parasympathetic_rebound'=any(flags) as rebound
from safety
{% endmacro %}
