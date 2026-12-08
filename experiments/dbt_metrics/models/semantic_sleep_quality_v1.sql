{{ config(enabled=var('semantic_shadow', false) or var('tenant_native_catalog', false), materialized='ephemeral' if var('tenant_native_catalog', false) else 'view',
    post_hook='alter view {{ this }} set (security_invoker=true)') }}

-- This is the app's formula with main-night-specific inputs. An archived
-- same-day ReadinessEvidence bundle is required to reproduce a past screen.
with selected as (
    select c.*, n.duration_hours,n.duration_assessment,n.claim_eligibility,
           case when c.awake_minutes is not null then 'recorded'
                -- The hourly cache drops zero-quantity sleep_awake rows, so a missing awake row whose
                -- deep+rem+core add up to the total (2%, the ok_awake_structural_zero rule of
                -- recovery_sleep_assessment_v1) is a recorded zero. Any other missing awake stays unknown.
                when c.deep_minutes is not null and c.rem_minutes is not null and c.core_minutes is not null
                  and n.duration_hours>0
                  and abs(c.deep_minutes+c.rem_minutes+c.core_minutes-n.duration_hours*60)/(n.duration_hours*60)<=0.020000001
                then 'structural_zero'
                when c.continuity_reason='continuous_recording' and c.awakening_count=0
                  and c.deep_minutes is not null and c.rem_minutes is not null and c.core_minutes is not null
                then 'not_observed' else 'missing' end as awake_basis
    from {{ ref('semantic_sleep_continuity_v1') }} c
    left join {{ source('source_data','completed_night_sleep') }} n using (wake_date)
), inputs as (
    select c.wake_date,c.awake_basis,c.duration_hours as total_hours,c.deep_minutes::double precision/60 as deep_hours,
           c.rem_minutes::double precision/60 as rem_hours,
           -- Audit sleep #4 / plan D-13: awake that was not recorded and does not follow from the stages
           -- is unknown (NULL), never an inferred zero; a structural zero is a recorded zero.
           case when c.awake_basis='recorded' then c.awake_minutes::double precision/60
                when c.awake_basis='structural_zero' then 0::double precision end as awake_hours,
           {% if var('archived_profile_fields', false) %}g.goal_hours::double precision{% else %}null::double precision{% endif %} as sleep_need_hours,
           case when c.source is null then 'no_canonical_night'
                when c.duration_hours<=0 then 'no_positive_duration'
                when c.capture_completeness<>'complete' then 'incomplete_capture'
                when c.duration_assessment<>'plausible' then 'duration_not_plausible'
                when c.stage_reason not in ('recorded_episode','matched_day_summary') then c.stage_reason
                when c.deep_minutes is null or c.rem_minutes is null or c.awake_basis='missing' then 'missing_stage_components'
                when c.finalization_state<>'final' or c.claim_eligibility<>'eligible' then 'night_not_final_eligible'
                when c.awake_basis='not_observed' then 'awake_not_observed'
                when c.stage_reason='recorded_episode' and c.continuity_reason in ('gaps_in_episode','open_awake_boundary') then c.continuity_reason
                else c.stage_reason end as quality_basis
    from selected c
    {% if var('archived_profile_fields', false) %}
    -- The manual goal in force on that wake date (latest effective_date on or before it).
    left join lateral (
        select a.goal_hours from {{ ref('archived_sleep_goal_v1') }} a
        where a.effective_date <= c.wake_date order by a.effective_date desc, a.version desc limit 1
    ) g on true
    {% endif %}
), attributed as (
    select *,quality_basis in ('recorded_episode','matched_day_summary','gaps_in_episode','open_awake_boundary') as evidence_present,
           case when quality_basis in ('recorded_episode','matched_day_summary','gaps_in_episode','open_awake_boundary') then 'ok' else 'missing' end as evidence_freshness,
           case when quality_basis in ('recorded_episode','matched_day_summary') then 'final'
                when quality_basis in ('gaps_in_episode','open_awake_boundary') then 'low' else 'provisional' end as evidence_confidence
    from inputs
)
select evaluated.*, (quality->>'score_pct')::integer as quality_score_pct
from ({{ semantic_sleep_quality('attributed') }}) evaluated
