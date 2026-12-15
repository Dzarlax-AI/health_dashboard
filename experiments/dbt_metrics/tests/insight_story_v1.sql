with sample as (
 select '{"part":"evening","history":[],"facts":{"today_load":{"domain":"activity"},"today_steps":{},"energy_same_hour":{"gap":12,"domain":"energy"},"energy_authoritative_state":{}}}'::jsonb payload
), ordinary as ({{ insight_story_v1('select * from sample') }}),
late as ({{ insight_story_v1("select payload||'{\"changes\":[\"today_load\"]}'::jsonb as payload from sample") }}),
repeated as ({{ insight_story_v1("select payload||'{\"history\":[{\"age\":1,\"topics\":[\"energy_same_hour\"]}]}'::jsonb as payload from sample") }}),
related as ({{ insight_story_v1("select payload||'{\"history\":[{\"age\":2,\"topics\":[\"today_energy_path\"]}]}'::jsonb as payload from sample") }}),
sport as (select '{"facts":{"recent_workout":{"today":true,"sport":"Tennis"}},"history":[{"age":2,"topics":["recent_workout"],"sport":"Walking"}]}'::jsonb payload),
different as ({{ insight_story_v1('select * from sport') }}),
same as ({{ insight_story_v1("select replace(payload::text,'Walking','Tennis')::jsonb payload from sport") }}),
pulse as (select '{"part":"evening","facts":{"today_load":{},"today_stress":{},"stress_coverage":{}}}'::jsonb payload),
routine as ({{ insight_story_v1('select * from pulse') }}),
pulse_only as ({{ insight_story_v1("select payload #- '{facts,today_load}' as payload from pulse") }}),
empty_day as ({{ insight_story_v1("select '{\"facts\":{}}'::jsonb as payload") }}),
sparse as ({{ insight_story_v1("select '{\"facts\":{\"today_load\":{},\"today_stress\":{}}}'::jsonb as payload") }})
select 'reference' where (select theme from ordinary) is distinct from 'energy'
union all select 'update' where (select theme from late) is distinct from 'activity'
union all select 'repeat' where (select theme from repeated) is distinct from 'activity'
union all select 'empty' where exists(select from empty_day)
union all select 'sparse' where (select ids from sparse) is distinct from array['today_load']
union all select 'related story' where (select theme from related) is distinct from 'activity'
union all select 'sport' where (select (basis::jsonb->>'repeated')::int from different) is distinct from 0 or (select (basis::jsonb->>'repeated')::int from same) is distinct from 6
union all select 'routine pulse' where (select theme from routine) is distinct from 'activity' or (select theme from pulse_only) is distinct from 'stress'
