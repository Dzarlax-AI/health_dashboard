-- The reference is used to score changes only. The morning classifier
-- must never inherit a high level from a different version of its inputs.
with inputs(scenario,day_id,raw_level,raw_hr,raw_hrv,stable_level,stable_hr,stable_hrv) as (
    values ('full',1,'high',true,false,'moderate',false,true),
           ('full',2,'low',true,false,'low',false,false),
           ('full',3,'moderate',false,true,'moderate',false,true),
           ('gap',1,'low',false,false,'low',false,false),
           ('gap',2,'high',true,false,'moderate',false,false),
           ('gap',3,'moderate',true,false,'low',false,false),
           ('switch',1,'moderate',false,true,'moderate',false,true),
           ('switch',2,'low',true,false,'low',false,false),
           ('switch',3,'high',false,true,'low',false,false)
), results as ({{ stand_illness_safety_v1('inputs') }}),
expected(mode,scenario,want_caps,want_high_added,want_lost,want_context,want_flags,want_removed) as (
    values ('original','full',2,0,0,1,2,0),
           ('union','full',2,0,0,1,2,0),
           ('original','gap',1,1,2,1,1,2),
           ('union','gap',1,1,2,1,1,2),
           ('original','switch',2,1,0,1,2,1),
           ('union','switch',2,1,0,1,2,1)
)
select mode,scenario
from expected full join results using(mode,scenario)
where days is distinct from 3 or want_caps is null or high<>1 or lowered_high<>0
   or caps<>want_caps or new_high<>want_high_added or lost_caps<>want_lost
   or context_only<>want_context or flagged<>want_flags or lost_flags<>want_removed
   or new_flags<>case when scenario='switch' and mode='union' then 0 else want_high_added end or added_vs_raw<>0 or raised_high<>0
