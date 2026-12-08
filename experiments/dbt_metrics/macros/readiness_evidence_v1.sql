{% macro readiness_evidence_v1(inputs) %}
/*
  Readiness evidence classification. Parity with storage buildReadinessEvidence
  and sleepQualityEvidence. `inputs` columns: profile, capture, date text,
  latest jsonb {date,hrv,rhr,slp,deep,rem,core,awake,resp,night_hr,infer_zero_awake}, fresh jsonb
  {hrv,rhr,slp,deep,rem,core,awake,resp,hrv_n,rhr_n,resp_n} (NULL = no fresh row).
  infer_zero_awake (default false) = false keeps a missing awake value missing
  (published sleep blocks state their own awake time). Output: one row per input; evidence is a jsonb object shaped like
  health.ReadinessEvidenceInput (components carry value, present, freshness,
  confidence, sample_count, missing_reason). HRV confidence: >=4 samples final,
  otherwise provisional; a stale component is provisional; a missing one keeps
  the default final with missing_reason. Sleep "quality" is deep share of the
  night (owner decision D3: kept as is).
*/
with i as (
    select profile,capture,date,latest,fresh,coalesce(latest->>'date','') as ld from {{ inputs }}
), picked as (
    select i.profile,i.capture,i.date,i.ld,k.key,
           coalesce(f.fv,case when i.ld=i.date then f.lv end) as v,
           case when f.fv is not null then i.date when f.lv is not null and i.ld=i.date then i.ld end as sd
    from i
    cross join (values ('hrv'),('rhr'),('slp'),('deep'),('rem'),('core'),('awake'),('resp')) k(key)
    cross join lateral (select (i.fresh->>k.key)::float8 as fv,(i.latest->>k.key)::float8 as lv) f
), p as (
    select pk.profile,pk.capture,pk.date,pk.ld,
           max(v) filter (where key='hrv') as hrv_v,max(sd) filter (where key='hrv') as hrv_sd,
           max(v) filter (where key='rhr') as rhr_v,max(sd) filter (where key='rhr') as rhr_sd,
           max(v) filter (where key='slp') as slp_v,max(sd) filter (where key='slp') as slp_sd,
           max(v) filter (where key='deep') as deep_v,max(sd) filter (where key='deep') as deep_sd,
           max(v) filter (where key='rem') as rem_v,max(sd) filter (where key='rem') as rem_sd,
           max(v) filter (where key='core') as core_v,max(sd) filter (where key='core') as core_sd,
           max(v) filter (where key='awake') as awake_v,max(sd) filter (where key='awake') as awake_sd,
           max(v) filter (where key='resp') as resp_v,max(sd) filter (where key='resp') as resp_sd
    from picked pk group by pk.profile,pk.capture,pk.date,pk.ld
), withzero as (
    select p.*,i.latest,i.fresh,
           -- Zero awake rows are not stored: a night with total and every asleep stage is a measured zero.
           case when awake_v is null and slp_v is not null and deep_v is not null and rem_v is not null and core_v is not null
                     and coalesce((i.latest->>'infer_zero_awake')::boolean,false)
                then 0::float8 else awake_v end as awake_f,
           case when awake_v is null and slp_v is not null and deep_v is not null and rem_v is not null and core_v is not null
                     and coalesce((i.latest->>'infer_zero_awake')::boolean,false)
                then p.date else awake_sd end as awake_fsd
    from p join i on i.profile=p.profile and i.capture=p.capture
), comps as (
    select profile,capture,date,'HRV' as field,'heart_rate_variability' as metric,hrv_v as v,coalesce(hrv_sd,'') as sd,
           coalesce((fresh->>'hrv_n')::int,0) as n,true as is_hrv,false as detail_gap from withzero
    union all select profile,capture,date,'RHR','resting_heart_rate',rhr_v,coalesce(rhr_sd,''),coalesce((fresh->>'rhr_n')::int,0),false,false from withzero
    union all select profile,capture,date,'OvernightHR','baseline_hr_overnight',(latest->>'night_hr')::float8,ld,0,false,false from withzero
    union all select profile,capture,date,'SleepDuration','sleep_total',slp_v,coalesce(slp_sd,''),0,false,false from withzero
    union all select profile,capture,date,'SleepDeep','sleep_deep',deep_v,coalesce(deep_sd,''),0,false,false from withzero
    union all select profile,capture,date,'SleepREM','sleep_rem',rem_v,coalesce(rem_sd,''),0,false,false from withzero
    union all select profile,capture,date,'SleepCore','sleep_core',core_v,coalesce(core_sd,''),0,false,false from withzero
    union all select profile,capture,date,'SleepAwake','sleep_awake',awake_f,coalesce(awake_fsd,''),0,false,false from withzero
    union all select profile,capture,date,'Respiratory','respiratory_rate',resp_v,coalesce(resp_sd,''),coalesce((fresh->>'resp_n')::int,0),false,false from withzero
    union all select profile,capture,date,'SleepQuality','sleep_quality',
               case when slp_v>0 and deep_v is not null and awake_f is not null then deep_v/slp_v*100 end,
               coalesce(slp_sd,''),0,false,(slp_v>0 and (deep_v is null or awake_f is null)) from withzero
), classified as (
    select *,(v is not null and sd<>'') as present from comps
), evidence as (
    select profile,capture,date,field,
           jsonb_build_object('metric',metric,'value',v,'present',present,'evaluated_date',date,'source_date',sd,
               'freshness',case when not present then 'missing' when sd<>date then 'stale' else 'ok' end,
               'sample_count',n,
               'confidence',case when present and is_hrv then case when n>=4 then 'final' else 'provisional' end
                                 when present and sd<>date then 'provisional' else 'final' end,
               'missing_reason',case when present then ''
                                     when detail_gap then 'missing_sleep_stage_details'
                                     else 'missing_same_day_value' end) as component
    from classified
)
select profile,capture,
       jsonb_build_object('Date',date)||jsonb_object_agg(field,component) as evidence
from evidence group by profile,capture,date
{% endmacro %}
