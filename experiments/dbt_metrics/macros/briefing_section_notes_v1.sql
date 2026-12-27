{% macro briefing_section_notes_v1(inputs) %}
/*
  Notes, trends and explanation steps of the four briefing sections (sleep,
  recovery, activity, cardio). `inputs` has one row per (profile,capture):
  inputs jsonb {raw:{Steps,Cal,Exercise,SpO2,VO2,Resp,HRV,RHR newest-first,
  SleepNights, LatestDeepH, LatestRemH, SleepRegularityIndex,
  SleepRegularityNights, NightWindow, AsOf{metric: date}}, headline}, and the columns
  sections, components, fractions, sleep of briefing_sections.
  Output: details jsonb {section: [{key,value,note,trend,as_of,extra}]} in display
  order, summaries jsonb {section: {key,value}}, steps jsonb {section: [{key,value,aux,points,max}]}.
  A value is the latest observation of its series with the date it belongs to
  (as_of), never an average standing in for a missing day; notes are
  localisation keys. Thresholds are the former Go scoreSleep, scoreRecovery,
  scoreActivity and scoreCardio rules.
*/
with i as (
    select profile,capture,inputs->'raw' as raw,coalesce(inputs->>'headline','') as headline,
           sections,components,fractions,sleep from {{ inputs }}
), cmp as (
    select i.profile,i.capture,k.name,
           (i.components->k.name->>'n')::int as n,(i.components->k.name->>'recent3')::float8 as recent3,
           (i.components->k.name->>'change3')::float8 as change3,(i.components->k.name->>'change7')::float8 as change7,
           (i.components->k.name->>'threshold')::float8 as threshold,(i.components->k.name->>'points')::int as points,
           (i.components->k.name->>'ready')::boolean as ready,
           (select x.v::float8 from jsonb_array_elements_text(nullif(i.raw->k.name,'null'::jsonb)) with ordinality x(v,ord)
            where x.v is not null order by x.ord limit 1) as latest,
           coalesce((i.raw->>'NightWindow')::boolean,false) and m.section='recovery' as night,i.raw->'AsOf'->>m.metric as as_of,m.section,m.ord
    from i cross join (values ('Steps','step_count','activity',1),('Cal','active_energy','activity',2),
         ('Exercise','apple_exercise_time','activity',3),('SpO2','blood_oxygen_saturation','cardio',1),
         ('VO2','vo2_max','cardio',2),('Resp','respiratory_rate','cardio',3),
         ('HRV','heart_rate_variability','recovery',1),('RHR','resting_heart_rate','recovery',2)) m(name,metric,section,ord)
    cross join lateral (select m.name) k
    where i.components ? m.name
), series_details as (
    select profile,capture,section,ord,lower(name) as key,latest as value,as_of,
      case name
        when 'Steps' then case when change3 is null then '' when change3>10 then 'steps_note_good' when change3<-20 then 'steps_note_low' else 'steps_note_normal' end
        when 'Cal' then case when change3 is null then '' when change3>10 then 'cal_note_high' when change3<-15 then 'cal_note_low' else 'cal_note_normal' end
        when 'Exercise' then case when recent3>=30 then 'ex_note_good' else 'ex_note_low' end
        when 'SpO2' then case when latest<95 then 'spo2_note_low' else 'spo2_note_good' end
        when 'VO2' then case when change3>3 then 'vo2_note_good' when change3<-5 then 'vo2_note_decline' else 'vo2_note_stable' end
        when 'Resp' then case when latest<12 or latest>20 then 'resp_note_outside' else 'resp_note_normal' end
        when 'HRV' then case when change7>threshold then 'hrv_note_good' when change7<-threshold then 'hrv_note_low' else 'hrv_note_stable' end
        when 'RHR' then case when change7<-3 then 'rhr_note_low' when change7>5 then 'rhr_note_high' else 'rhr_note_normal' end
      end as note,
      case name
        when 'Steps' then case when change3>3 then 'up' when change3<-3 then 'down' else 'stable' end
        when 'Cal' then case when change3>3 then 'up' when change3<-3 then 'down' else 'stable' end
        when 'VO2' then case when change3>3 then 'up' when change3<-3 then 'down' else 'stable' end
        when 'Exercise' then case when recent3>=30 then 'up' when recent3>=15 then 'stable' else 'down' end
        when 'SpO2' then case when latest>=95 then 'up' else 'down' end
        when 'Resp' then case when latest>=12 and latest<=20 then 'up' else 'down' end
        when 'HRV' then case when change7>3 then 'up' when change7<-3 then 'down' else 'stable' end
        when 'RHR' then case when change7<-3 then 'up' when change7>3 then 'down' else 'stable' end
      end as trend,
      case when night then '{"night":true}'::jsonb else '{}'::jsonb end as extra
    from cmp
    where (name in ('Steps','Cal','Exercise','SpO2','VO2','Resp') and n>=3) or (name in ('HRV','RHR') and ready)
), sleep_details as (
    select i.profile,i.capture,'sleep'::text as section,d.ord,d.key,d.value,d.as_of,d.note,d.trend,d.extra
    from i join lateral (
        select 1 as ord,'duration' as key,(i.sleep->>'today')::float8 as value,i.sleep->>'today_date' as as_of,
               case when pct>5 then 'sleep_dur_more' when pct<-5 then 'sleep_dur_less' else 'sleep_dur_stable' end as note,
               case when pct>3 then 'up' when pct<-3 then 'down' else 'stable' end as trend,'{}'::jsonb as extra
        from (select case when (i.sleep->>'baseline')::float8=0 then 0
                     else ((i.sleep->>'today')::float8-(i.sleep->>'baseline')::float8)/(i.sleep->>'baseline')::float8*100 end as pct) p
        where i.sleep is not null
        union all
        select 2,'deep',pct,i.sleep->>'today_date',case when pct<15 then 'sleep_deep_low' else 'sleep_deep_good' end,
               case when pct>=15 then 'up' else 'down' end,'{}'::jsonb
        from (select (i.raw->>'LatestDeepH')::float8/(i.sleep->>'today')::float8*100 as pct) p
        where i.sleep is not null and (i.raw->>'LatestDeepH') is not null and (i.sleep->>'today')::float8>0
        union all
        select 3,'rem',pct,i.sleep->>'today_date',case when pct<20 then 'sleep_rem_low' else 'sleep_rem_good' end,
               case when pct>=20 then 'up' else 'stable' end,'{}'::jsonb
        from (select (i.raw->>'LatestRemH')::float8/(i.sleep->>'today')::float8*100 as pct) p
        where i.sleep is not null and (i.raw->>'LatestRemH') is not null and (i.sleep->>'today')::float8>0
        union all
        select 4,'regularity',(i.sleep->>'sri')::float8,null,
               case when (i.sleep->>'sri')::float8>=75 then 'sleep_reg_regular' when (i.sleep->>'sri')::float8<50 then 'sleep_reg_irregular' else 'sleep_reg_moderate' end,
               case when (i.sleep->>'sri')::float8>=75 then 'up' when (i.sleep->>'sri')::float8<50 then 'down' else 'stable' end,
               jsonb_build_object('sri',true,'nights',coalesce((i.raw->>'SleepRegularityNights')::int,0))
        where i.sleep is not null and (i.sleep->>'sri') is not null
        union all
        select 4,'regularity',(i.sleep->>'sd')::float8,null,
               case when (i.sleep->>'sd')::float8<=0.5 then 'sleep_reg_regular' when (i.sleep->>'sd')::float8>1.0 then 'sleep_reg_irregular' else 'sleep_reg_moderate' end,
               case when (i.sleep->>'sd')::float8<=0.5 then 'up' when (i.sleep->>'sd')::float8>1.0 then 'down' else 'stable' end,
               jsonb_build_object('sri',false)
        where i.sleep is not null and (i.sleep->>'sri') is null and (i.sleep->>'nights')::int>=10
    ) d on true
), all_details as (
    select profile,capture,section,ord,key,value,as_of,note,trend,extra from series_details
    union all select * from sleep_details
), details as (
    select profile,capture,jsonb_object_agg(section,items) as details from (
        select profile,capture,section,jsonb_agg(jsonb_build_object('key',key,'value',value,'note',note,'trend',trend,
               'as_of',coalesce(as_of,''),'extra',extra) order by ord) as items
        from all_details group by 1,2,3) g group by 1,2
), summary_rows as (
    select i.profile,i.capture,s.section,
           case s.section
             when 'sleep' then 'sleep_summary_'||(i.sections->>'sleep')
             when 'recovery' then case when i.sections->>'recovery'='fair' and i.headline='stress'
                                            and coalesce((i.fractions->>'recovery')::float8,0)>=0.75 then 'rec_summary_fair_stress'
                                       else 'rec_summary_'||(i.sections->>'recovery') end
             when 'activity' then 'act_summary_'||(i.sections->>'activity')
             when 'cardio' then 'cardio_summary_'||(i.sections->>'cardio') end as key,
           case s.section when 'sleep' then (i.sleep->>'recent')::float8
                          when 'activity' then case when (i.components->'Steps'->>'n')::int>=3 then (i.components->'Steps'->>'recent3')::float8 else 0 end
                          else 0 end as value
    from i cross join (values ('sleep'),('recovery'),('activity'),('cardio')) s(section)
    where coalesce(i.sections->>s.section,'')<>''
), summaries as (
    select profile,capture,jsonb_object_agg(section,jsonb_build_object('key',key,'value',value)) as summaries
    from summary_rows group by 1,2
), step_rows as (
    select i.profile,i.capture,'sleep'::text as section,x.ord,x.key,x.value,null::float8 as aux,x.points,x.max
    from i cross join lateral (values
        (1,'duration',(i.sleep->>'recent')::float8,(i.sleep->>'p_duration')::int,3),
        (2,'deep',(i.sleep->>'deep_pct')::float8,(i.sleep->>'p_deep')::int,2),
        (3,'awake',case when (i.sleep->>'awake_ok')::boolean then (i.sleep->>'awake3')::float8 end,(i.sleep->>'p_awake')::int,1),
        (4,'regularity',coalesce((i.sleep->>'sri')::float8,case when (i.sleep->>'nights')::int>=10 then (i.sleep->>'sd')::float8 end),(i.sleep->>'p_regularity')::int,1),
        (5,'total',null::float8,(i.sleep->>'points')::int,7)) x(ord,key,value,points,max)
    where i.sleep is not null
    union all
    select profile,capture,'recovery',case name when 'HRV' then 1 else 2 end,lower(name),change7,
           case when name='HRV' then threshold end,points,2
    from cmp where (name='HRV' or name='RHR') and ready
), steps as (
    select profile,capture,jsonb_object_agg(section,items) as steps from (
        select profile,capture,section,jsonb_agg(jsonb_build_object('key',key,'value',value,'aux',aux,'points',points,'max',max) order by ord) as items
        from step_rows group by 1,2,3) g group by 1,2
)
select i.profile,i.capture,coalesce(d.details,'{}'::jsonb) as details,coalesce(s.summaries,'{}'::jsonb) as summaries,
       coalesce(t.steps,'{}'::jsonb) as steps
from i left join details d using(profile,capture) left join summaries s using(profile,capture) left join steps t using(profile,capture)
{% endmacro %}
