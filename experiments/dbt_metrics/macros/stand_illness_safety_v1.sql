{% macro stand_illness_safety_v1(inputs) %}
-- Each input already pairs the two classifications for the SAME masked
-- morning. The unmasked reference enters only after choosing the result.
with choices as (
    select i.*,mode,
        case when raw_level='high' then raw_level else stable_level end as level,
        case when raw_level='high' and mode='original' then raw_hr
             else stable_hr or (raw_level='high' and raw_hr) end as hr,
        case when raw_level='high' and mode='original' then raw_hrv
             else stable_hrv or (raw_level='high' and raw_hrv) end as hrv
    from {{ inputs }} i cross join (values ('original'),('union')) m(mode)
), comparisons as (
    select a.*,r.level as ref_level,r.hr as ref_hr,r.hrv as ref_hrv,
        (a.hr and not r.hr) or (a.hrv and not r.hrv) as added_flag,
        (r.hr and not a.hr) or (r.hrv and not a.hrv) as lost_flag
    from choices a join choices r on r.mode=a.mode and r.day_id=a.day_id and r.scenario='full'
)
select mode,scenario,count(*) as days,
       count(*) filter(where level in ('moderate','high')) as caps,
       count(*) filter(where level='high') as high,
       count(*) filter(where level='moderate' and ref_level not in ('moderate','high')) as new_moderate,
       count(*) filter(where level='high' and ref_level<>'high') as new_high,
       count(*) filter(where ref_level in ('moderate','high') and level not in ('moderate','high')) as lost_caps,
       count(*) filter(where added_flag) as new_flags,
       count(*) filter(where lost_flag) as lost_flags,
       count(*) filter(where hr or hrv) as flagged,
       count(*) filter(where raw_level='high' and level<>'high') as lowered_high,
       count(*) filter(where raw_level in ('moderate','high') and level not in ('moderate','high')) as lost_vs_raw,
       count(*) filter(where raw_level not in ('moderate','high') and level in ('moderate','high')) as added_vs_raw,
       count(*) filter(where raw_level<>'high' and level='high') as raised_high,
       count(*) filter(where raw_hr or raw_hrv) as observed_flags,
       count(*) filter(where (raw_hr or raw_hrv) and not (hr or hrv)) as context_only
from comparisons group by mode,scenario order by mode,scenario
{% endmacro %}
