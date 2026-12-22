{{ config(enabled=var('hdbt_decision_worker', false), materialized='table', alias='hdbt_w_readiness') }}
-- Readiness receipts of formula 3 (readiness_score_v1), formula 4 (readiness_score_v4), formula 5
-- (readiness_score_v5), formula 6 (readiness_score_v6: formula 5 with the HRV z on the ln scale) and formula 7
-- (readiness_headline_v6 then readiness_score_v7: heart-rate spread floor and baseline freshness) and formula 8
-- (readiness_headline_v6 then readiness_score_v8: no long-sleep penalty, today's night counted once) are evaluated side by side; each result is published under
-- its own formula_version. Formula 4 receipts carry the raw inputs of headline_v1, formula 5 receipts the
-- night series NightHR / NightHRV (instead of the HRV / RHR day arrays) plus HeadlineSleep / HeadlineAwake,
-- the inputs of headline_v2: the headline cap is decided here by the same macro the Go evaluator runs.
with receipts as (
    select j.decision_key, j.input_hash, j.formula_version, j.inputs
    from {{ adapter.quote(target.schema) }}.hdbt_decision_inputs j
    join {{ adapter.quote(target.schema) }}.hdbt_i_decisions using(metric,decision_key,input_hash)
    where j.metric='readiness' and j.formula_version in (3,4,5,6,7,8,9)
), parsed as (
    select j.input_hash as case_id, j.formula_version, current_user::text as profile,
           i."Date" as target_date, j.inputs->>'reader' as reader,
           i."HRV" as hrv, i."RHR" as rhr, i."Sleep" as sleep,
           i."HRVPresent" as hrv_present, i."RHRPresent" as rhr_present, i."SleepPresent" as sleep_present,
           i."LowQuality" as low_sleep_quality, i."Provisional" as hrv_provisional,
           i."Samples" as hrv_samples, i."Illness" as illness,
           i."HeadlineRHR" as h_rhr, i."HeadlineHRV" as h_hrv, i."HeadlineSleep" as h_sleep, i."HeadlineAwake" as h_awake,
           i."NightHR" as night_hr, i."NightHRV" as night_hrv, i."NightHRVQuality" as night_hrv_quality,
           true as captured
    from receipts j
    cross join lateral jsonb_to_record(j.inputs->'effective') as i(
        "Date" text, "HRV" float8[], "RHR" float8[], "Sleep" float8[],
        "HRVPresent" boolean, "RHRPresent" boolean, "SleepPresent" boolean,
        "LowQuality" boolean, "Provisional" boolean, "Samples" int, "Illness" text,
        "HeadlineRHR" float8[], "HeadlineHRV" float8[], "HeadlineSleep" float8[], "HeadlineAwake" float8,
        "NightHR" jsonb, "NightHRV" jsonb, "NightHRVQuality" text)
    where j.decision_key=(j.inputs->>'reader')||'/'||i."Date"
), inputs3 as (
    select case_id, profile, target_date, reader, hrv, rhr, sleep, hrv_present, rhr_present, sleep_present,
           low_sleep_quality, hrv_provisional, hrv_samples, illness, ''::text as headline, captured
    from parsed where formula_version=3
), eligibility3 as (
    {{ readiness_effective_eligibility_v1('inputs3') }}
), hrv_scores3 as (
    {{ readiness_hrv_math_v1('eligibility3') }}
), captures3 as (
    select *, weighted_z as hrv_weighted_z, component_weight as hrv_weight, skip_reason as hrv_reason
    from hrv_scores3
), scores3 as (
    {{ readiness_score_v1('captures3') }}
), raw_inputs4 as (
    select * from parsed where formula_version=4
), headlines4 as (
    {{ readiness_headline_v4('raw_inputs4') }}
), inputs4 as (
    select r.case_id, r.profile, r.target_date, r.reader, r.hrv, r.rhr, r.sleep, r.hrv_present, r.rhr_present,
           r.sleep_present, r.low_sleep_quality, r.hrv_provisional, r.hrv_samples, r.illness, h.headline, r.captured
    from raw_inputs4 r join headlines4 h using (case_id)
), eligibility4 as (
    {{ readiness_effective_eligibility_v1('inputs4') }}
), hrv_scores4 as (
    {{ readiness_hrv_math_v1('eligibility4') }}
), captures4 as (
    select *, weighted_z as hrv_weighted_z, component_weight as hrv_weight, skip_reason as hrv_reason
    from hrv_scores4
), scores4 as (
    {{ readiness_score_v4('captures4') }}
), raw_inputs5 as (
    select * from parsed where formula_version=5
), headlines5 as (
    {{ readiness_headline_v5('raw_inputs5') }}
), inputs5 as (
    select r.case_id, r.profile, r.target_date, r.reader, r.night_hr, r.night_hrv, r.night_hrv_quality, r.sleep,
           r.sleep_present, r.low_sleep_quality, r.illness, h.headline, r.captured
    from raw_inputs5 r join headlines5 h using (case_id)
), scores5 as (
    {{ readiness_score_v5('inputs5') }}
), raw_inputs6 as (
    -- Formula 6 receipts have the shape of formula 5; only the HRV z of the score differs (ln scale).
    select * from parsed where formula_version=6
), headlines6 as (
    {{ readiness_headline_v5('raw_inputs6') }}
), inputs6 as (
    select r.case_id, r.profile, r.target_date, r.reader, r.night_hr, r.night_hrv, r.night_hrv_quality, r.sleep,
           r.sleep_present, r.low_sleep_quality, r.illness, h.headline, r.captured
    from raw_inputs6 r join headlines6 h using (case_id)
), scores6 as (
    {{ readiness_score_v6('inputs6') }}
), raw_inputs7 as (
    -- Formula 7 receipts have the shape of formula 5; the score and the headline differ (readiness_score_v7).
    select * from parsed where formula_version=7
), headlines7 as (
    {{ readiness_headline_v6('raw_inputs7') }}
), inputs7 as (
    select r.case_id, r.profile, r.target_date, r.reader, r.night_hr, r.night_hrv, r.night_hrv_quality, r.sleep,
           r.sleep_present, r.low_sleep_quality, r.illness, h.headline, r.captured
    from raw_inputs7 r join headlines7 h using (case_id)
), scores7 as (
    {{ readiness_score_v7('inputs7') }}
), raw_inputs8 as (
    -- Formula 9 is the arithmetic of formula 8 on the nights of one device, so its receipts are scored here too.
    -- Formula 8 receipts have the shape of formula 5 and the headline of formula 7; the score is readiness_score_v8.
    select * from parsed where formula_version in (8,9)
), headlines8 as (
    {{ readiness_headline_v6('raw_inputs8') }}
), inputs8 as (
    select r.case_id, r.profile, r.target_date, r.reader, r.night_hr, r.night_hrv, r.night_hrv_quality, r.sleep,
           r.sleep_present, r.low_sleep_quality, r.illness, h.headline, r.captured
    from raw_inputs8 r join headlines8 h using (case_id)
), scores8 as (
    {{ readiness_score_v8('inputs8') }}
)
select 'readiness'::text as metric, reader||'/'||target_date as decision_key,
       case_id as input_hash, 3 as formula_version,
       jsonb_build_object('RawScore',raw_score,'DisplayScore',display_score,
                          'Confidence',coalesce(confidence,''),'CapReason',coalesce(cap_reason,'')) as result
from scores3
union all
select 'readiness'::text, reader||'/'||target_date, case_id, 4,
       jsonb_build_object('RawScore',raw_score,'DisplayScore',display_score,
                          'Confidence',coalesce(confidence,''),'CapReason',coalesce(cap_reason,''),
                          'Status',status,'PresentWeight',present_weight,
                          'Components',to_jsonb(coalesce(components_present,'{}'::text[])))
from scores4

union all
select 'readiness'::text, reader||'/'||target_date, case_id, 5,
       jsonb_build_object('RawScore',raw_score,'DisplayScore',display_score,
                          'Confidence',coalesce(confidence,''),'CapReason',coalesce(cap_reason,''),
                          'Status',status,'PresentWeight',present_weight,
                          'Components',to_jsonb(coalesce(components_present,'{}'::text[])))
from scores5

union all
select 'readiness'::text, reader||'/'||target_date, case_id, 6,
       jsonb_build_object('RawScore',raw_score,'DisplayScore',display_score,
                          'Confidence',coalesce(confidence,''),'CapReason',coalesce(cap_reason,''),
                          'Status',status,'PresentWeight',present_weight,
                          'Components',to_jsonb(coalesce(components_present,'{}'::text[])))
from scores6

union all
select 'readiness'::text, reader||'/'||target_date, case_id, 7,
       jsonb_build_object('RawScore',raw_score,'DisplayScore',display_score,
                          'Confidence',coalesce(confidence,''),'CapReason',coalesce(cap_reason,''),
                          'Status',status,'PresentWeight',present_weight,
                          'Components',to_jsonb(coalesce(components_present,'{}'::text[])))
from scores7

union all
select 'readiness'::text, reader||'/'||target_date, case_id,
       (select p.formula_version from raw_inputs8 p where p.case_id=scores8.case_id),
       jsonb_build_object('RawScore',raw_score,'DisplayScore',display_score,
                          'Confidence',coalesce(confidence,''),'CapReason',coalesce(cap_reason,''),
                          'Status',status,'PresentWeight',present_weight,
                          'Components',to_jsonb(coalesce(components_present,'{}'::text[])))
from scores8
