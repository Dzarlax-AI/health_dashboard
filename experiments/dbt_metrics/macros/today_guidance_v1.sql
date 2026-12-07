{% macro today_guidance_v1() %}
-- One row per case in the inputs relation: case_id, energy_action, readiness_status,
-- readiness_confidence, readiness_reason, illness_confidence, sleep_confidence. NULL
-- readiness_status means no readiness state; readiness_reason is the readiness cap reason (NULL
-- when none); NULL sleep_confidence means no sleep quality; NULL or empty energy_action
-- yields no row. Rank: rest 0 < active_recovery 1 < moderate 2 < push_hard 3, unknown ranks 2.
with ranked as (
    select i.*,
           case i.illness_confidence when 'high' then 'rest' when 'moderate' then 'active_recovery' end as illness_cap_action,
           coalesce(i.illness_confidence in ('high','moderate'), false) as illness_locked,
           case i.illness_confidence when 'high' then 'low' when 'moderate' then 'provisional' else 'final' end as confidence_illness,
           (coalesce(i.readiness_status,'') = 'fresh' and coalesce(i.readiness_confidence,'') = 'final') as readiness_full,
           -- Data really incomplete: the status says so, or the cap reason is a data-arrival reason.
           -- 'rhr_missing_overnight_hr_available' surfaces as status 'capped', so only the reason tells it apart.
           (coalesce(i.readiness_status,'') in ('missing','stale','data_accruing','low_coverage')
            or coalesce(i.readiness_reason,'') in ('missing_same_day_evidence','hrv_provisional','hrv_sparse',
                                                  'rhr_missing_overnight_hr_available','sleep_quality_low')) as readiness_data_pending,
           (i.readiness_status is null or i.readiness_confidence = 'low'
            or i.readiness_status in ('missing','stale','low_coverage')) as readiness_low
    from {{ inputs }} i
    where nullif(i.energy_action,'') is not null
), classified as (
    -- A rule cap (status 'capped': headline caps, illness) is not missing data: name the rule.
    select r.*,
           (r.readiness_status = 'capped' and not r.readiness_data_pending) as readiness_rule_capped,
           case when r.readiness_status = 'capped' and not r.readiness_data_pending
                then case when coalesce(r.readiness_reason,'') in ('stress_headline','sleep_debt_headline',
                                                                   'illness_suspicion_high','illness_suspicion_moderate')
                          then r.readiness_reason else 'generic' end end as readiness_cap_key
    from ranked r
), after_illness as (
    select r.*,
           case when r.illness_cap_action is not null
                 and (case r.energy_action when 'rest' then 0 when 'active_recovery' then 1 when 'moderate' then 2 when 'push_hard' then 3 else 2 end)
                   > (case r.illness_cap_action when 'rest' then 0 else 1 end)
                then r.illness_cap_action else r.energy_action end as action_illness
    from classified r
), after_readiness as (
    select a.*,
           case when a.readiness_full then a.action_illness
                when a.action_illness = 'push_hard' then 'moderate' else a.action_illness end as action_readiness,
           (not a.readiness_full and a.action_illness = 'push_hard') as readiness_capped,
           case when a.readiness_full then a.confidence_illness
                when a.readiness_low then 'low'
                when a.confidence_illness = 'final' then 'provisional'
                else a.confidence_illness end as confidence_readiness,
           case when not a.readiness_full and a.action_illness = 'push_hard' and not a.illness_locked
                then (case when a.readiness_rule_capped then 'readiness_capped' else 'readiness_pending' end)
                else 'energy' end as reason_readiness
    from after_illness a
), after_sleep as (
    select a.*,
           (a.sleep_confidence is distinct from 'final' and a.action_readiness = 'push_hard') as sleep_capped,
           case when a.sleep_confidence is not distinct from 'final' then a.action_readiness
                when a.action_readiness = 'push_hard' then 'moderate' else a.action_readiness end as action_final,
           case when a.sleep_confidence is not distinct from 'final' then null
                when a.sleep_confidence is null or a.sleep_confidence = 'missing' then 'sleep_missing'
                when a.sleep_confidence = 'low' then 'sleep_low'
                when a.confidence_readiness = 'final' then 'sleep_partial' end as sleep_reason
    from after_readiness a
)
select s.case_id,
       s.action_final as action,
       case when s.sleep_reason in ('sleep_missing','sleep_low') then 'low'
            when s.sleep_reason = 'sleep_partial' then 'provisional'
            else s.confidence_readiness end as confidence,
       case when s.sleep_capped and s.sleep_reason is not null
                 and not s.illness_locked and s.reason_readiness = 'energy'
            then s.sleep_reason else s.reason_readiness end as reason_code,
       s.energy_action as base_action,
       s.illness_cap_action as illness_cap,
       case when s.reason_readiness = 'readiness_capped' then s.readiness_cap_key end as cap_key,
       s.readiness_capped, s.sleep_capped,
       (s.illness_locked or s.reason_readiness <> 'energy') as reason_locked
from after_sleep s
{% endmacro %}
