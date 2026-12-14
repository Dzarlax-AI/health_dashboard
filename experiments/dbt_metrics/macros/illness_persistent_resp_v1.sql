{% macro illness_persistent_resp_v1(inputs) %}
-- Each pair belongs to one morning. Select the entire explanation with
-- its decision. Joint support is never presented as a measured z-score.
with paired as (
    select r.*, s.confidence as stable_level,s.pattern as stable_pattern,s.signals as stable_signals,
           r.confidence='high' or (r.confidence='moderate' and s.confidence not in ('moderate','high')
             and r.signals @> '[{"kind":"objective_persistence","status":"ok","contributes":true}]'
             and r.signals @> '[{"kind":"metric","category":"respiratory","status":"ok","contributes":true}]'
           ) as keep_original
    from {{ inputs }} r join {{ inputs }} s using(profile)
    where r.capture='original' and s.capture='joint'
)
select profile, case when keep_original then signals else (
          select coalesce(jsonb_agg(case
            when e->>'kind'='autonomic_pattern' or e->>'metric'='resting_heart_rate'
              then jsonb_set(e,'{z_score}',coalesce(doc#>'{rhr,z_score}','null'::jsonb),false)
            when e->>'metric'='heart_rate_variability'
              then jsonb_set(e,'{z_score}',coalesce(doc#>'{hrv,z_score}','null'::jsonb),false)
            else e end order by pos),'[]'::jsonb)
          from jsonb_array_elements(stable_signals) with ordinality x(e,pos)
       ) end as signals,
       case when keep_original then confidence else stable_level end as confidence,
       case when keep_original then pattern else stable_pattern end as pattern
from paired
{% endmacro %}
