-- Same observed inputs on two days, different full-series histories.
-- Both decisions must agree. Only the evaluation should differ.
with examples(scenario,day_id,raw_level,raw_hr,stable_level,stable_hr,signals) as (
    values ('full',1,'moderate',true,'moderate',true,null::jsonb),
           ('full',2,'low',false,'low',false,null),
           ('full',3,'high',true,'low',false,null),
           ('full',4,'moderate',true,'moderate',true,null),
           ('full',5,'low',false,'low',false,null),
           ('mask',5,'moderate',true,'low',false,'[{"kind":"metric","category":"respiratory","strength":"mild"}]'),
           ('mask',1,'moderate',true,'low',false,'[{"metric":"resting_heart_rate","strength":"strong"},
               {"kind":"metric","category":"respiratory","strength":"mild"},
               {"kind":"objective_persistence","strength":"mild"}]'),
           ('mask',2,'moderate',true,'low',false,'[{"metric":"resting_heart_rate","strength":"strong"},
               {"kind":"metric","category":"respiratory","strength":"mild"},
               {"kind":"objective_persistence","strength":"mild"}]'),
           ('mask',3,'high',true,'low',false,null),
           ('mask',4,'moderate',true,'low',false,'[{"kind":"objective_persistence","strength":"mild"}]')
), inputs as (
    select *,false as raw_hrv,false as stable_hrv,null::jsonb as stable_signals,
           null::text as live_level,null::boolean as live_hr,null::boolean as live_hrv from examples
), results as ({{ stand_illness_moderate_v1('inputs') }}),
expected(mode,n,r,added) as (
    values ('baseline',0,0,0),('night',2,1,1),('resp',0,0,0),
           ('both',0,0,0),('repeat',3,2,1),('strong-repeat',3,2,1),
           ('both-strong',0,0,0),('persistent-oxygen',0,0,0),
           ('persistent-resp',2,1,1),('persistent-night',2,1,1),
           ('stable-repeat',0,0,0),('three',0,0,0),('stable-pulse',0,0,0),
           ('persistent-other',2,1,1),('persistent-alone',1,1,0),('all',4,2,2)
)
select mode from expected full join (select * from results where scenario='mask') m using(mode)
where days is distinct from 5 or n is null or lowered_high<>0 or new_high<>0
   or dropped<>4 or supported<>2 or rescued<>n or recovered<>r
   or new_moderate<>added or new_flags<>added or lost<>2-r
