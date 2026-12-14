{% macro stand_illness_moderate_v1(inputs) %}
-- One profile, one candidate, one row per replay morning. The reference
-- participates only in evaluation, never in choosing today's restriction.
with facts as materialized (
    select i.*, coalesce(i.stable_signals @> '[{"kind":"objective_persistence"}]',false) as stable_repeat,
           coalesce(s.oxygen,false) as oxygen, coalesce(s.resp,false) as resp,
           coalesce(s.three,false) as three, raw_level='moderate' and stable_level not in ('moderate','high') as dropped,
           coalesce(s.strong_night,false) as strong_night,
           coalesce(s.strong_resp,false) as strong_resp,
           coalesce(s.prodrome,false) as prodrome,
           coalesce(s.persistence,false) as persistence
    from {{ inputs }} i
    cross join lateral (
        select bool_or(category='oxygen') as oxygen, bool_or(category='respiratory' and kind='metric' and strength in ('mild','strong')) as resp,
               bool_or(kind='objective_persistence' and strength='strong') as three,
               bool_or(metric in ('resting_heart_rate','heart_rate_variability') and strength='strong') as strong_night,
               bool_or(category='respiratory' and strength='strong') as strong_resp,
               bool_or(kind='autonomic_pattern') as prodrome,
               bool_or(kind='objective_persistence') as persistence
        from jsonb_to_recordset(i.signals) s(metric text,kind text,category text,strength text)
    ) s
), decisions as materialized (
    select f.*,v.mode,dropped and v.confirmed as rescued,
           case when raw_level='high' then 'high'
                when dropped and v.confirmed then 'moderate' else stable_level end as level,
           case when raw_level='high' or (dropped and v.confirmed) then raw_hr else stable_hr end as hr,
           case when raw_level='high' or (dropped and v.confirmed) then raw_hrv else stable_hrv end as hrv
    from facts f
    cross join lateral (values
        ('baseline',false),('night',strong_night),('resp',strong_resp),
        ('both',raw_hr and raw_hrv),('repeat',prodrome or persistence),
        ('strong-repeat',strong_night or prodrome or persistence),
        ('both-strong',strong_resp and strong_night),
        ('persistent-oxygen',persistence and oxygen),
        ('persistent-resp',persistence and resp),
        ('persistent-night',persistence and strong_night),
        ('stable-repeat',stable_repeat and persistence),
        ('three',three),('stable-pulse',persistence and stable_hr),
        ('persistent-other',persistence and (resp or oxygen)),
        ('persistent-alone',persistence and not (resp or oxygen)),
        ('all',true)
    ) v(mode,confirmed)
), comparisons as (
    select a.*,r.level as ref_level,r.hr as ref_hr,r.hrv as ref_hrv,
           r.raw_level as original_full
    from decisions a join decisions r on r.mode=a.mode and r.day_id=a.day_id and r.scenario='full'
)
select mode,scenario,count(*) as days,
       count(*) filter(where dropped) as dropped,
       count(*) filter(where dropped and original_full in ('moderate','high')) as supported,
       count(*) filter(where rescued) as rescued,
       count(*) filter(where rescued and original_full in ('moderate','high')) as recovered,
       count(*) filter(where level='moderate' and ref_level not in ('moderate','high')) as new_moderate,
       count(*) filter(where level='high' and ref_level<>'high') as new_high,
       count(*) filter(where (hr and not ref_hr) or (hrv and not ref_hrv)) as new_flags,
       count(*) filter(where raw_level='high' and level<>'high') as lowered_high,
       count(*) filter(where ref_level in ('moderate','high') and level not in ('moderate','high')) as lost,
       count(*) filter(where dropped and prodrome) as load_cases,
       count(*) filter(where dropped and persistence) as persistent_cases,
       count(*) filter(where dropped and raw_hr) as hr_cases,
       count(*) filter(where dropped and raw_hrv) as hrv_cases,
       count(*) filter(where level in ('moderate','high') and raw_level not in ('moderate','high')) as added_vs_raw,
       count(*) filter(where mode='persistent-resp' and live_level is not null
           and (level,hr,hrv) is distinct from (live_level,live_hr,live_hrv)) as mismatch
from comparisons group by mode,scenario order by mode,scenario
{% endmacro %}
