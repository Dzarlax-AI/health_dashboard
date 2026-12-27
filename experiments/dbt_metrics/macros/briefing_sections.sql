{% macro briefing_sections(captures) %}
-- Usual, one rule per kind of value:
--  * Steps and Cal: the last 3 values against the median of the 28 before them,
--    at least 10 (the usual day of grid_daily_baselines_v1). The caller leaves the
--    unfinished today out of Steps, Cal and Exercise;
--  * sleep: the usual field of the latest night (usual_hours of grid_sleep_days);
--  * VO2 is measured a few times a month and has no usual value: its last 3 values
--    are compared with the mean of the window, as a trend;
--  * HRV and RHR: places are calendar days, null is a day without a value. The
--    last 7 against days 8..30, at least 7 there: the window of the readiness
--    score, whose night values the caller passes.
with series as (
    select c.profile,c.capture,series.name,count(x.value) as n,
           avg(x.value::float8) filter (where position<=3) as recent3,
           avg(x.value::float8) filter (where position<=7) as recent7,
           avg(x.value::float8) filter (where position>7) as baseline,
           stddev_pop(x.value::float8) filter (where position>7) as baseline_sd,
           count(x.value) filter (where position<=7) as recent_n,count(x.value) filter (where position>7) as baseline_n,
           percentile_cont(0.5) within group (order by x.value::float8) filter (where position between 4 and 31 and x.value::float8>0) as usual,
           count(x.value) filter (where position between 4 and 31 and x.value::float8>0) as usual_n,
           avg(x.value::float8) as mean,stddev_pop(x.value::float8) as sd
    from {{ captures }} c
    cross join (values ('Steps'),('Cal'),('Exercise'),('SpO2'),('VO2'),('Resp'),
                       ('HRV'),('RHR')) series(name)
    left join lateral jsonb_array_elements_text(coalesce(nullif(c.inputs->'raw'->series.name,'null'::jsonb),'[]'))
        with ordinality x(value,position) on true
    group by c.profile,c.capture,series.name
), scores as (
    select *, case when name in ('Steps','Cal') then case when usual_n>=10 then (recent3-usual)/usual*100 end
                else coalesce((recent3-mean)/nullif(mean,0)*100,0) end as change3,
           coalesce((recent7-baseline)/nullif(baseline,0)*100,0) as change7,
           case when baseline>0 and baseline_sd>0 then least(15,greatest(3,baseline_sd/baseline*100)) else 5 end as threshold
    from series
), components as (
    select *,case
      when name in ('Steps','Cal') and change3 is not null then case when change3 > -10 then 2 when change3 > -30 then 1 else 0 end
      when name='Exercise' and n>=3 then case when recent3>=30 then 2 when recent3>=15 then 1 else 0 end
      when name='SpO2' and n>=3 then case when recent3>=95 then 2 when recent3>=92 then 1 else 0 end
      when name='VO2' and n>=3 then case when change3 > -3 then 2 when change3 > -8 then 1 else 0 end
      when name='Resp' and n>=3 then case when recent3 between 12 and 20 then 2 when recent3 between 10 and 24 then 1 else 0 end
      when name='HRV' and baseline_n>=7 and recent_n>=1 then case when change7>threshold then 2 when change7 > -threshold then 1 else 0 end
      when name='RHR' and baseline_n>=7 and recent_n>=1 then case when change7 < -2 then 2 when change7<3 then 1 else 0 end
    end as points from scores
), section_scores as (
    select profile,capture,case when name in ('Steps','Cal','Exercise') then 'activity'
                               when name in ('SpO2','VO2','Resp') then 'cardio' else 'recovery' end as section,
           bool_or(n>0 and name<>'Exercise') as present,avg(points)/2 as fraction
    from components group by 1,2,3
), classified as (
    select s.profile,s.capture,section,case when fraction is null then ''
         when fraction >= case when section='recovery' then 0.75 else 0.7 end then
             case when section='recovery' and c.inputs->>'headline'='stress' then 'fair' else 'good' end
         when fraction>=0.4 then 'fair' else 'low' end as status
    from section_scores s join {{ captures }} c using(profile,capture) where present
), nights as (
    -- Recorded nights, newest first: the aligned SleepNights input, or for undated
    -- inputs the Sleep/Deep/Awake arrays read as contiguous nights.
    select c.profile,c.capture,n.ord::int as ord,(n.night->>'sleep')::float8 as sleep,
           (n.night->>'deep')::float8 as deep,(n.night->>'awake')::float8 as awake,n.night->>'date' as night_date,(n.night->>'usual')::float8 as usual
    from {{ captures }} c
    cross join lateral (
        select night,ord from jsonb_array_elements(case when jsonb_typeof(c.inputs->'raw'->'SleepNights')='array'
            then c.inputs->'raw'->'SleepNights' else '[]'::jsonb end) with ordinality x(night,ord)
        union all
        select jsonb_build_object('sleep',s.v::float8,'deep',d.v::float8,'awake',a.v::float8),s.ord
        from jsonb_array_elements_text(coalesce(nullif(c.inputs->'raw'->'Sleep','null'::jsonb),'[]')) with ordinality s(v,ord)
        left join jsonb_array_elements_text(coalesce(nullif(c.inputs->'raw'->'Deep','null'::jsonb),'[]')) with ordinality d(v,ord) on d.ord=s.ord
        left join jsonb_array_elements_text(coalesce(nullif(c.inputs->'raw'->'Awake','null'::jsonb),'[]')) with ordinality a(v,ord) on a.ord=s.ord
        where jsonb_typeof(c.inputs->'raw'->'SleepNights') is distinct from 'array'
    ) n
), sleep_agg as (
    select profile,capture,count(*) as nights,
           avg(sleep) filter (where ord<=3) as recent,max(usual) filter (where ord=1) as usual,stddev_pop(sleep) as sd,
           count(*) filter (where ord<=3) as recent_n,
           count(deep) filter (where ord<=3) as deep_n,avg(deep) filter (where ord<=3) as deep3,
           count(awake) filter (where ord<=3) as awake_n,avg(awake) filter (where ord<=3) as awake3,
           max(sleep) filter (where ord=1) as today,max(night_date) filter (where ord=1) as today_date
    from nights where sleep>0 group by 1,2
), sleep_points as (
    select s.profile,s.capture,s.recent,s.usual,s.sd,s.nights,s.today,s.today_date,
       (s.recent_n=3 and s.deep_n=3 and s.recent>0) as deep_ok,
       case when s.recent_n=3 and s.deep_n=3 and s.recent>0 then s.deep3/s.recent*100 end as deep_pct,
       (s.recent_n=3 and s.awake_n=3) as awake_ok,s.awake3,
       (c.inputs->'raw'->>'SleepRegularityIndex')::float8 as sri,
       case when s.recent>=7 then 3 when s.recent>=6 then 2 when s.recent>=5 then 1 else 0 end as p_duration,
       case when s.recent_n=3 and s.deep_n=3 and s.recent>0 and s.deep3/s.recent*100>=15 then 2
            when s.recent_n=3 and s.deep_n=3 and s.recent>0 and s.deep3/s.recent*100>=10 then 1 else 0 end as p_deep,
       case when s.recent_n=3 and s.awake_n=3 and s.awake3<0.5 then 1 else 0 end as p_awake,
       case when (c.inputs->'raw'->>'SleepRegularityIndex') is not null
                 then case when (c.inputs->'raw'->>'SleepRegularityIndex')::float8>=75 then 1 else 0 end
            when s.nights>=10 and s.sd<=0.5 then 1 else 0 end as p_regularity
    from sleep_agg s join {{ captures }} c using(profile,capture)
), sleep_scored as (
    select *,p_duration+p_deep+p_awake+p_regularity as points from sleep_points
), statuses as (
    select * from classified union all
    select profile,capture,'sleep',case when points>=5 and recent>=6 then 'good'
           when recent>=6 or (points>=3 and recent>=5) then 'fair' else 'low' end from sleep_scored
)
select c.profile,c.capture,coalesce(jsonb_object_agg(section,status) filter(where section is not null),'{}') as sections,
       case when count(*) filter(where status='low')>=2 then 'low'
            when count(*) filter(where status in ('fair','low'))>count(*) filter(where status='good') then 'fair'
            else 'good' end as overall,
       (select coalesce(jsonb_object_agg(k.name,jsonb_build_object('n',k.n,'ready',k.baseline_n>=7 and k.recent_n>=1,'recent3',k.recent3,'recent7',k.recent7,
               'baseline',k.baseline,'change3',k.change3,'change7',k.change7,'threshold',k.threshold,'points',k.points)),'{}')
        from components k where k.profile=c.profile and k.capture=c.capture) as components,
       (select coalesce(jsonb_object_agg(f.section,f.fraction),'{}') from section_scores f
        where f.profile=c.profile and f.capture=c.capture and f.fraction is not null) as fractions,
       (select to_jsonb(p)-'profile'-'capture' from sleep_scored p where p.profile=c.profile and p.capture=c.capture) as sleep
from {{ captures }} c left join statuses using(profile,capture) group by 1,2
{% endmacro %}
