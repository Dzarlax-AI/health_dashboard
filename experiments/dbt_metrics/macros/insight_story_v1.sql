{% macro insight_story_v1(inputs) %}
with packet as ({{ inputs }}),
facts as (
 select key as id,value as f from packet,jsonb_each(payload->'facts')
), angles(theme,lead,support,period) as (values
 ('sleep','sleep_phase_reference',array['sleep_score_factors','sleep_canonical_comparison'],'morning'),
 ('nights','sleep_recent_four_day_pattern',array['sleep_canonical_comparison','morning_comparison'],'morning'),
 ('recovery','recovery_score_factors',array['morning_comparison','sleep_score_factors'],'morning'),
 ('energy','energy_same_hour',array['energy_authoritative_state','today_energy_path'],'evening'),
 ('change','today_energy_path',array['energy_authoritative_state','today_load'],'evening'),
 ('activity','today_load',array['today_steps','activity_recent_steps_trend'],'day'),
 ('session','today_workout_1',array['today_workout_2'],'day'),
 ('session','recent_workout',array['today_workout_2'],'day'),
 ('stress','today_stress',array['stress_coverage'],'day'),
 ('night','sleep_score_factors',array['sleep_canonical_comparison'],'morning')
), families as (
 select *,case when theme in ('sleep','night','nights') then 'sleep'
               when theme='change' then 'energy' else theme end as family
 from angles
), mentions as (
 select distinct age,family from packet,
 jsonb_to_recordset(payload->'history') h(age int,topics jsonb,sport text)
 cross join families where age between 0 and 14 and topics ? lead
 and (family<>'session' or age=0 or nullif(sport,'')=payload->'facts'->lead->>'sport')
), candidates as (
 select theme,lead,array_prepend(lead,array(select x from unnest(support) x where payload->'facts' ? x)) as ids,
 case when period=payload->>'part' then 3 when period='day' and payload->>'part'<>'morning' then 2 else 0 end as timely,
 case when payload->'changes' ? lead then 12 else 0 end as changed,
 case when theme='session' then case when payload->'facts' ? 'today_workout_2' then 6 else 4 end else 0 end +
 case when (f->>'pattern')::boolean then 3 else 0 end +
 case when f->>'gap' is not null then least(7,round(abs((f->>'gap')::numeric)/3)) else 0 end as unusual,
 case when payload->'partial' ? (f->>'domain') then 3 else 0 end as uncertainty,
 least(12,coalesce((select sum(case when age<=1 then 8 when age<=3 then 6 when age<=7 then 4 else 1 end)
 from mentions m where m.family=a.family),0)) as repeated
 from packet,families a join facts on lead=id
 where (lead<>'recent_workout' or (f->>'today')::boolean)
 and (theme<>'stress' or payload->'facts' ? 'stress_coverage')
), ranked as (
 select *, timely+changed+unusual+least(2,cardinality(ids)-1)-uncertainty-repeated as score
 from candidates where cardinality(ids)>1 or unusual>0 or theme in ('session','activity')
)
select theme,ids,(to_jsonb(ranked)-'ids'-'theme')::text as basis
from ranked order by
 -- Coverage alone does not make routine pulse variation a story.
 (theme='stress' and unusual=0 and changed=0), score desc,lead limit 1
{% endmacro %}
