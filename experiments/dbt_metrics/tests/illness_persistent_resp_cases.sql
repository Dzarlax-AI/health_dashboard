-- Independent pairs, including an absent respiratory metric and a
-- substituted decision score that must never reach a displayed z-score.
with cases(profile,level,resp,repeated,expected) as (
    values ('a','moderate',true,true,'moderate'),('b','moderate',true,false,'low'),
           ('c','moderate',false,true,'low'),('d','high',false,false,'high')
), inputs as (
    select profile,'original' as capture,level as confidence,'raw' as pattern,
           '{"rhr":{"z_score":0.8}}'::jsonb as doc,
           (case when resp then '[{"kind":"metric","category":"respiratory","status":"ok","contributes":true,"strength":"mild"}]'::jsonb else '[]' end)
           || (case when repeated then '[{"kind":"objective_persistence","status":"ok","contributes":true}]'::jsonb else '[]' end) as signals
    from cases
    union all
    select profile,'joint','low','stable','{}','[{"metric":"resting_heart_rate","z_score":2}]'
    from cases
), results as ({{ illness_persistent_resp_v1('inputs') }})
select profile from cases left join results using(profile)
where confidence is distinct from expected
   or pattern is distinct from case when expected='low' then 'stable' else 'raw' end
   or (expected='low' and (signals#>>'{0,z_score}')::float8 is distinct from 0.8)
