{% set native = var('tenant_native_catalog', false) %}
{{ config(enabled=native or var('readiness_score_shadow', false), materialized='ephemeral' if native else 'view', post_hook="alter view {{ this }} set (security_invoker = true)") }}
with {% if not native %}captures as (
    select s.*, h.weighted_z as hrv_weighted_z, h.component_weight as hrv_weight,
           h.current_ms, h.recent7_mean_ms, h.baseline_mean_ms, h.baseline_sd_ms, h.z_today, h.z_trend,
           h.evidence_present as hrv_present, h.skip_reason as hrv_reason,
           h.snapshot_state='captured' and h.skip_reason is distinct from 'invalid_snapshot' as captured
    from {{ source('readiness_captures','readiness_score_inputs') }} s
    left join {{ ref('semantic_readiness_hrv_component_v1') }} h
      on h.profile=s.profile and h.snapshot_id=s.hrv_snapshot_id
      and h.target_date=s.target_date and h.reader=s.reader
)
, {% endif %}all_scores as (
{% if not native %}
select score.*, score.reader <> 'morning' or exists (
    select from {{ source('readiness_captures','readiness_score_inputs') }} c
    where c.profile=score.profile and c.case_id=score.case_id and c.headline is not null
) as has_final_context from (
    -- Captures come from the live Go reader, which writes formula 4.
    select {{ readiness_v3_columns() }} from ({{ readiness_score_v4('captures') }}) as v4_capture
) as score

{% endif %}
{% if native or var('decision_journal_replay', false) %}
{% if not native %}union all{% endif %}
select journal_replay.*, reader <> 'morning' or case_id like 'briefing:%' as has_final_context from (
    with journal as (
        select (case j.metric when 'today_briefing' then 'briefing:' else 'journal:' end||j.input_hash)::text as case_id,current_user::text as profile,
               j.formula_version,
               i."Date"::date as target_date, j.inputs->>'reader' as reader,
               i."HRV" as hrv, i."RHR" as rhr, i."Sleep" as sleep,
               i."HRVPresent" as hrv_present, i."RHRPresent" as rhr_present, i."SleepPresent" as sleep_present,
               i."LowQuality" as low_sleep_quality, i."Provisional" as hrv_provisional,
               i."Samples" as hrv_samples, case when 'high' in (i."Illness",j.inputs->>'final_illness') then 'high'
                    when 'moderate' in (i."Illness",j.inputs->>'final_illness') then 'moderate'
                    else i."Illness" end as illness, j.inputs->>'headline' as packet_headline,
               i."HeadlineRHR" as h_rhr, i."HeadlineHRV" as h_hrv, i."HeadlineSleep" as h_sleep, i."HeadlineAwake" as h_awake,
               i."NightHR" as night_hr, i."NightHRV" as night_hrv, i."NightHRVQuality" as night_hrv_quality,
               true as captured
        from {{ source('source_data','hdbt_decision_inputs') }} j
        cross join lateral jsonb_to_record(j.inputs->'effective') as i(
              "Date" text, "HRV" float8[], "RHR" float8[], "Sleep" float8[],
              "HRVPresent" boolean, "RHRPresent" boolean, "SleepPresent" boolean,
              "LowQuality" boolean, "Provisional" boolean, "Samples" int, "Illness" text,
              "HeadlineRHR" float8[], "HeadlineHRV" float8[], "HeadlineSleep" float8[], "HeadlineAwake" float8,
              "NightHR" jsonb, "NightHRV" jsonb, "NightHRVQuality" text)
        where (j.metric='readiness' or (j.metric='today_briefing' and jsonb_typeof(j.inputs->'headline')='string'
              and jsonb_typeof(j.inputs->'final_illness')='string')) and j.formula_version in (3,4,5,6,7,8,9)
        {% if native %}and j.metric='today_briefing' and j.inputs->>'reader'='morning'
          and (case when j.formula_version in (5,6,7,8,9)
                    then j.inputs->'effective' ?& array['Date','NightHR','NightHRV','Sleep','SleepPresent','LowQuality','Illness']
                    else j.inputs->'effective' ?& array['Date','HRV','RHR','Sleep','HRVPresent','RHRPresent','SleepPresent',
                                                        'LowQuality','Provisional','Samples','Illness'] end)
          and (j.inputs#>>'{effective,Date}')=j.decision_key {% endif %}
    ), inputs as (
        select case_id,profile,target_date,reader,hrv,rhr,sleep,hrv_present,rhr_present,sleep_present,low_sleep_quality,
               hrv_provisional,hrv_samples,illness,packet_headline as headline,captured from journal where formula_version=3
    ), eligibility as (
        {{ readiness_effective_eligibility_v1('inputs') }}
    ), hrv_scores as (
        {{ readiness_hrv_math_v1('eligibility') }}
    ), retained as (
        select *,weighted_z as hrv_weighted_z, component_weight as hrv_weight, skip_reason as hrv_reason from hrv_scores
    ), v3 as (
        {{ readiness_score_v1('retained') }}
    ), journal4 as (
        select * from journal where formula_version=4
    ), headlines4 as (
        {{ readiness_headline_v4('journal4') }}
    ), inputs4 as (
        select j.case_id,j.profile,j.target_date,j.reader,j.hrv,j.rhr,j.sleep,j.hrv_present,j.rhr_present,j.sleep_present,
               j.low_sleep_quality,j.hrv_provisional,j.hrv_samples,j.illness,
               -- the receipt's own headline inputs decide; a briefing receipt without them keeps its packet headline
               case when j.h_rhr is not null or j.h_hrv is not null or j.h_sleep is not null then h.headline
                    else coalesce(j.packet_headline,'') end as headline,j.captured
        from journal4 j join headlines4 h using (case_id)
    ), eligibility4 as (
        {{ readiness_effective_eligibility_v1('inputs4') }}
    ), hrv_scores4 as (
        {{ readiness_hrv_math_v1('eligibility4') }}
    ), retained4 as (
        select *,weighted_z as hrv_weighted_z, component_weight as hrv_weight, skip_reason as hrv_reason from hrv_scores4
    ), v4 as (
        {{ readiness_score_v4('retained4') }}
    ), journal5 as (
        select * from journal where formula_version=5
    ), headlines5 as (
        {{ readiness_headline_v5('journal5') }}
    ), inputs5 as (
        select j.case_id,j.profile,j.target_date,j.reader,j.night_hr,j.night_hrv,j.night_hrv_quality,j.sleep,
               j.sleep_present,j.low_sleep_quality,j.illness,
               case when j.h_sleep is not null then h.headline
                    else coalesce(j.packet_headline,'') end as headline,j.captured
        from journal5 j join headlines5 h using (case_id)
    ), v5 as (
        {{ readiness_score_v5('inputs5') }}
    ), journal6 as (
        select * from journal where formula_version=6
    ), headlines6 as (
        {{ readiness_headline_v5('journal6') }}
    ), inputs6 as (
        select j.case_id,j.profile,j.target_date,j.reader,j.night_hr,j.night_hrv,j.night_hrv_quality,j.sleep,
               j.sleep_present,j.low_sleep_quality,j.illness,
               case when j.h_sleep is not null then h.headline
                    else coalesce(j.packet_headline,'') end as headline,j.captured
        from journal6 j join headlines6 h using (case_id)
    ), v6 as (
        {{ readiness_score_v6('inputs6') }}
    ), journal7 as (
        select * from journal where formula_version=7
    ), headlines7 as (
        {{ readiness_headline_v6('journal7') }}
    ), inputs7 as (
        select j.case_id,j.profile,j.target_date,j.reader,j.night_hr,j.night_hrv,j.night_hrv_quality,j.sleep,
               j.sleep_present,j.low_sleep_quality,j.illness,
               case when j.h_sleep is not null then h.headline
                    else coalesce(j.packet_headline,'') end as headline,j.captured
        from journal7 j join headlines7 h using (case_id)
    ), v7 as (
        {{ readiness_score_v7('inputs7') }}
    ), journal8 as (
        select * from journal where formula_version in (8,9)
    ), headlines8 as (
        {{ readiness_headline_v6('journal8') }}
    ), inputs8 as (
        select j.case_id,j.profile,j.target_date,j.reader,j.night_hr,j.night_hrv,j.night_hrv_quality,j.sleep,
               j.sleep_present,j.low_sleep_quality,j.illness,
               case when j.h_sleep is not null then h.headline
                    else coalesce(j.packet_headline,'') end as headline,j.captured
        from journal8 j join headlines8 h using (case_id)
    ), v8 as (
        {{ readiness_score_v8('inputs8') }}
    )
    select * from v3
    union all
    select {{ readiness_v3_columns() }} from v4
    union all
    select {{ readiness_v3_columns() }} from v5
    union all
    select {{ readiness_v3_columns() }} from v6
    union all
    select {{ readiness_v3_columns() }} from v7
    union all
    select {{ readiness_v3_columns() }} from v8
) journal_replay
{% endif %}

)
select case_id, profile, target_date, reader, status, hrv_contribution, rhr_contribution,
       sleep_contribution, hrv_skip_reason, rhr_skip_reason, sleep_skip_reason, weighted_sum,
       available_weight, raw_score,
       case when has_final_context then display_score end as display_score,
       case when has_final_context then band end as band,
       case when has_final_context then confidence end as confidence,
       case when has_final_context then cap_reason end as cap_reason,
       case when has_final_context and display_score is not null then 'readiness_legacy_alias' end as recovery_source,
       display_score as solver_display_score, confidence as solver_confidence, cap_reason as solver_cap_reason
from all_scores
