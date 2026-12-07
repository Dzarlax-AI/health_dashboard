{% macro headline_v1(inputs) %}
/*
  Daily headline (stress / sleep_debt / single deviation / stable). The Go evaluator is deleted; its results are pinned in
  fixtures/golden/headline_cases.json.gz. `inputs` columns: profile,
  capture, rhr float8[], hrv float8[], sleep float8[] (calendar-aligned,
  newest first, index 1 = LastDate, NULL = no data) and awake float8 (the
  LastDate night's awake hours, NULL = unknown). Output: one row per input
  with key (NULL = no headline), severity, metrics (contributing deltas),
  deviation ('above_baseline' / 'below_baseline' for single_deviation) and
  steps (signals fired, z, baseline, deltas, bounds applied).
*/
with src as (
    select profile,capture,rhr,hrv,sleep,awake from {{ inputs }}
), metric_set as (
    select s.profile,s.capture,m.metric,m.ord_metric,m.unit
    from src s
    cross join (values ('heart_rate_variability',1,'ms'),('resting_heart_rate',2,'bpm'),('sleep_total',3,'h')) m(metric,ord_metric,unit)
), points as (
    select s.profile,s.capture,m.metric,x.ordinal-1 as idx,x.value,(x.value is not null and x.value>0) as ok
    from src s
    cross join lateral (values ('heart_rate_variability',s.hrv),('resting_heart_rate',s.rhr),('sleep_total',s.sleep)) m(metric,arr)
    cross join lateral unnest(m.arr) with ordinality x(value,ordinal)
), agg as (
    select profile,capture,metric,
           max(value) filter (where idx=0) as today_v,
           coalesce(max(value) filter (where idx=1 and value>0),0) as prev_v,
           count(*) filter (where ok) as present,
           count(*) filter (where ok and idx>=7) as nb,
           sum(value order by idx) filter (where ok and idx>=7) as sum_b
    from points group by profile,capture,metric
), base as (
    select *,sum_b/nullif(nb,0)::float8 as base_avg from agg
), spread as (
    select b.profile,b.capture,b.metric,
           sqrt(sum((p.value-b.base_avg)*(p.value-b.base_avg) order by p.idx)/b.nb) as sd
    from base b join points p on p.profile=b.profile and p.capture=b.capture and p.metric=b.metric
    where p.ok and p.idx>=7 and b.nb>0
    group by b.profile,b.capture,b.metric,b.nb
), delta0 as (
    select m.profile,m.capture,m.metric,m.ord_metric,m.unit,b.today_v,coalesce(b.prev_v,0) as prev_v,
           coalesce(b.today_v is not null and b.today_v>0 and b.present>=9 and b.nb>=2,false) as has_delta,
           b.base_avg,sp.sd
    from metric_set m
    left join base b on b.profile=m.profile and b.capture=m.capture and b.metric=m.metric
    left join spread sp on sp.profile=m.profile and sp.capture=m.capture and sp.metric=m.metric
), delta as (
    select *,today_v-base_avg as delta_abs,
           case when base_avg=0 then 0::float8 else (today_v-base_avg)/base_avg*100 end as delta_pct,
           case when sd<1e-9 then 0::float8 else (today_v-base_avg)/sd end as z
    from delta0
), delta_json as (
    select *,case when has_delta then jsonb_build_object('metric',metric,'value',today_v,'baseline',base_avg,
                  'delta_abs',delta_abs,'delta_pct',delta_pct,'z_score',z,'unit',unit) end as dj,
           jsonb_build_object('metric',metric,'value',today_v,'baseline',0,'delta_abs',0,'delta_pct',0,'z_score',0,'unit',unit) as dv
    from delta
), signals as (
    select profile,capture,1 as ord,dj as sig from delta_json
        where metric='resting_heart_rate' and has_delta and delta_abs>=5
    union all
    select profile,capture,2,case when has_delta then dj else dv end from delta_json
        where metric='sleep_total' and today_v>0 and today_v<6.5
    union all
    select profile,capture,3,dj from delta_json
        where metric='heart_rate_variability' and has_delta and z<=-1
    union all
    select profile,capture,4,jsonb_build_object('metric','sleep_awake','value',awake,'baseline',0,'delta_abs',0,
                                                'delta_pct',0,'z_score',0,'unit','h')
        from src where awake>0.5
), stress as (
    select s.profile,s.capture,count(g.sig) as n,
           coalesce(jsonb_agg(g.sig order by g.ord) filter (where g.sig is not null),'[]'::jsonb) as metrics
    from src s left join signals g on g.profile=s.profile and g.capture=s.capture
    group by s.profile,s.capture
), debt as (
    select profile,capture,coalesce(today_v>0 and today_v<6.5,false) as fired,coalesce(today_v,0) as today,
           case when has_delta then dj else dv end as sig
    from delta_json where metric='sleep_total'
), cand as (
    select d.*,
           case metric when 'resting_heart_rate' then 3 when 'heart_rate_variability' then 5 else 0.5 end as min_abs,
           case metric when 'resting_heart_rate' then 15 when 'heart_rate_variability' then 60 else 100 end as max_vs_usual,
           case metric when 'resting_heart_rate' then 15 when 'heart_rate_variability' then 70 else 150 end as max_dod
    from delta_json d where has_delta
), cand_eval as (
    select c.*,
           not ((metric='sleep_total' and base_avg>0 and today_v<base_avg/3)
                or delta_pct='NaN'::float8 or abs(delta_pct)>max_vs_usual
                or (prev_v>0 and abs((today_v-prev_v)/prev_v*100)>max_dod)) as plausible,
           (abs(z)>=1.0 and abs(delta_abs)>=min_abs) as meaningful
    from cand c
), best as (
    select distinct on (profile,capture) profile,capture,metric,z,dj
    from cand_eval where plausible and meaningful
    order by profile,capture,abs(z) desc,ord_metric
), dev as (
    select s.profile,s.capture,
           coalesce(bool_or(e.metric is not null),false) as evaluated,
           coalesce(bool_or(not e.plausible),false) as rejected,
           coalesce(jsonb_agg(jsonb_build_object('metric',e.metric,'value',e.today_v,'baseline',e.base_avg,
               'delta_abs',e.delta_abs,'delta_pct',e.delta_pct,'z_score',e.z,'previous',e.prev_v,
               'min_abs',e.min_abs,'max_pct_vs_usual',e.max_vs_usual,'max_pct_day_over_day',e.max_dod,
               'plausible',e.plausible,'meaningful',e.meaningful) order by e.ord_metric) filter (where e.metric is not null),'[]'::jsonb) as candidates
    from src s left join cand_eval e on e.profile=s.profile and e.capture=s.capture
    group by s.profile,s.capture
), verdict as (
    select s.profile,s.capture,st.n as stress_n,st.metrics as stress_metrics,db.fired as debt_fired,db.today as debt_today,
           db.sig as debt_sig,dv.evaluated,dv.rejected,dv.candidates,b.metric as best_metric,b.z as best_z,b.dj as best_dj,
           case
               when st.n>=2 then 'stress'
               when db.fired then 'sleep_debt'
               when not dv.evaluated then null
               when b.metric is null and dv.rejected then null
               when b.metric is null then 'stable'
               else 'single_deviation' end as key
    from src s
    join stress st on st.profile=s.profile and st.capture=s.capture
    join debt db on db.profile=s.profile and db.capture=s.capture
    join dev dv on dv.profile=s.profile and dv.capture=s.capture
    left join best b on b.profile=s.profile and b.capture=s.capture
)
select profile,capture,key,
       case key when 'stress' then 'warning' when 'sleep_debt' then 'warning' when 'stable' then 'info'
                when 'single_deviation' then
                    case when (best_metric='heart_rate_variability' and best_z>0)
                           or (best_metric='resting_heart_rate' and best_z<0)
                           or (best_metric='sleep_total' and best_z>0) then 'positive'
                         when abs(best_z)>=1.5 then 'warning' else 'info' end end as severity,
       case key when 'stress' then stress_metrics when 'sleep_debt' then jsonb_build_array(debt_sig)
                when 'single_deviation' then jsonb_build_array(best_dj) end as metrics,
       case when key='single_deviation' then case when best_z>0 then 'above_baseline' else 'below_baseline' end end as deviation,
       jsonb_build_object(
           'thresholds',jsonb_build_object('rhr_elevate_abs_bpm',5,'sleep_debt_h',6.5,'hrv_depressed_z',-1,
                                           'awake_fragmented_h',0.5,'stress_signals_required',2,
                                           'min_abs_z',1.0,'warning_abs_z',1.5,'min_present_days',9,'min_baseline_days',2),
           'stress',jsonb_build_object('fired',stress_n,'signals',stress_metrics),
           'sleep_debt',jsonb_build_object('today_h',debt_today,'fired',debt_fired),
           'deviation',jsonb_build_object('evaluated',evaluated,'rejected_implausible',rejected,
                                          'selected',best_metric,'candidates',candidates)) as steps
from verdict
{% endmacro %}
