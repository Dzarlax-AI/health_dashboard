{% macro headline_v3(inputs) %}
/*
  Headline of readiness formula 7 (science audit stage 5) = headline_v2 with two changes; headline_v2 stays
  byte-identical for formulas 5 and 6:
    a. Freshness: a night channel also needs at least 3 of its baseline nights dated D-20..D-7
       (health.NightBaselineFreshMinNights). A baseline made of nights older than two weeks (the return
       after a break) gives no delta: no signal, no deviation candidate, never stress or a cap (rule 7).
    b. The night heart-rate z uses the spread floor of the shared night baseline: greatest(sd, 1 bpm), so
       a very regular baseline cannot turn a small rise into a large z (readiness formula 7 does the same).
    c. A night channel is a deviation candidate only with a night on D-1: headline_v2 skipped the day-over-day
       plausibility check when D-1 was missing, so removing yesterday's night could turn a rejected jump into a
       single_deviation warning (rule 7). Without D-1 the candidate is listed as not plausible.
    d. stress needs an autonomic signal (stress §3.15): two signals of which at least one is the night heart
       rate or HRV. Short sleep plus a long awake time alone is no longer stress (it can still be sleep_debt).
  Everything below describes headline_v2.
  Daily headline of readiness formula 5 (stress / sleep_debt / single deviation / stable); headline_v1 stays
  untouched for formulas 3 and 4. Same decision logic and thresholds as headline_v1 with three changes
  (docs/ai-plans/2026-12-08-readiness-v5-night-window.md, O5, W1):
    1. Heart rate and HRV are the night values of readiness formula 5, not day averages. `night_hr` and
       `night_hrv` are the receipt's jsonb arrays of {date, value, n, coverage_h, device, epoch, method,
       points_version} (any order, date = wake date, unique per channel). The heart rate signal is
       labelled night_heart_rate (headline_v1: resting_heart_rate); HRV keeps heart_rate_variability.
    2. A night channel needs the night dated D (target_date) and at least 7 baseline nights, the nights
       dated D-29..D-7 of the cohort (device + epoch + method, null-safe) of the night of D: the minimum
       of readiness_baseline_state_v2 (headline_v1 accepted 2). A night of another cohort never enters
       the baseline or the previous-night plausibility bound, so a cohort change leaves the baseline
       short and the channel absent. Nights dated after D are ignored. No present-days minimum applies
       to a night channel. A missing night of D or too few baseline nights give no delta: no signal and
       no deviation candidate. Missing data never fires stress, sleep_debt or a cap.
    3. Sleep is the calendar-aligned day series of headline_v1 (`sleep`, newest first, index 1 = D,
       NULL = no data) with its own rules: at least 9 present days and 2 baseline days (the sleep
       minimum of readiness_baseline_state_v2). `awake` is the night's awake hours (NULL = unknown).
  `inputs` columns: profile, capture, target_date (date or text), night_hr jsonb, night_hrv jsonb,
  sleep float8[], awake float8. Output: one row per input with key (NULL = no headline), severity,
  metrics, deviation and steps, the columns of headline_v1.
*/
with src as (
    select profile,capture,target_date::date as d0,night_hr,night_hrv,sleep,awake from {{ inputs }}
), metric_set as (
    select s.profile,s.capture,m.metric,m.ord_metric,m.unit
    from src s
    cross join (values ('heart_rate_variability',1,'ms'),('night_heart_rate',2,'bpm'),('sleep_total',3,'h')) m(metric,ord_metric,unit)
), night_rows as (
    select distinct on (s.profile,s.capture,x.metric,(e->>'date')::date)
           s.profile,s.capture,x.metric,s.d0,(e->>'date')::date as d,(e->>'value')::float8 as v,
           e->>'device' as device,e->>'epoch' as epoch,e->>'method' as method
    from src s
    cross join lateral (values ('heart_rate_variability',s.night_hrv),('night_heart_rate',s.night_hr)) x(metric,arr)
    cross join lateral jsonb_array_elements(case when jsonb_typeof(x.arr)='array' then x.arr else '[]'::jsonb end) e
    where (e->>'value') is not null and (e->>'date') is not null and (e->>'value')::float8>0
    order by s.profile,s.capture,x.metric,(e->>'date')::date
), night_points as (
    -- index = days back from D, as the index of a calendar-aligned day series; the cohort is the night of D's
    select r.profile,r.capture,r.metric,r.d0-r.d as idx,r.v as value,true as ok
    from night_rows r
    join night_rows t on t.profile=r.profile and t.capture=r.capture and t.metric=r.metric and t.d=t.d0
         and r.device is not distinct from t.device and r.epoch is not distinct from t.epoch
         and r.method is not distinct from t.method
    where r.d between r.d0-29 and r.d0
), points as (
    select profile,capture,metric,idx,value,ok from night_points
    union all
    select s.profile,s.capture,'sleep_total',x.ordinal-1,x.value,(x.value is not null and x.value>0)
    from src s cross join lateral unnest(s.sleep) with ordinality x(value,ordinal)
), agg as (
    select profile,capture,metric,
           max(value) filter (where idx=0) as today_v,
           coalesce(max(value) filter (where idx=1 and value>0),0) as prev_v,
           count(*) filter (where ok) as present,
           count(*) filter (where ok and idx>=7) as nb,
           count(*) filter (where ok and idx between 7 and 20) as nb_fresh,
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
           coalesce(b.today_v is not null and b.today_v>0
                    and case when m.metric='sleep_total' then b.present>=9 and b.nb>=2 else b.nb>=7 and b.nb_fresh>=3 end,false) as has_delta,
           b.base_avg,sp.sd
    from metric_set m
    left join base b on b.profile=m.profile and b.capture=m.capture and b.metric=m.metric
    left join spread sp on sp.profile=m.profile and sp.capture=m.capture and sp.metric=m.metric
), delta as (
    select *,today_v-base_avg as delta_abs,
           case when base_avg=0 then 0::float8 else (today_v-base_avg)/base_avg*100 end as delta_pct,
           case when metric='night_heart_rate' then (today_v-base_avg)/greatest(sd,1.0::float8)
                when sd<1e-9 then 0::float8 else (today_v-base_avg)/sd end as z
    from delta0
), delta_json as (
    select *,case when has_delta then jsonb_build_object('metric',metric,'value',today_v,'baseline',base_avg,
                  'delta_abs',delta_abs,'delta_pct',delta_pct,'z_score',z,'unit',unit) end as dj,
           jsonb_build_object('metric',metric,'value',today_v,'baseline',0,'delta_abs',0,'delta_pct',0,'z_score',0,'unit',unit) as dv
    from delta
), signals as (
    select profile,capture,1 as ord,dj as sig from delta_json
        where metric='night_heart_rate' and has_delta and delta_abs>=5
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
    select s.profile,s.capture,count(g.sig) as n,count(g.sig) filter (where g.ord in (1,3)) as n_autonomic,
           coalesce(jsonb_agg(g.sig order by g.ord) filter (where g.sig is not null),'[]'::jsonb) as metrics
    from src s left join signals g on g.profile=s.profile and g.capture=s.capture
    group by s.profile,s.capture
), debt as (
    select profile,capture,coalesce(today_v>0 and today_v<6.5,false) as fired,coalesce(today_v,0) as today,
           case when has_delta then dj else dv end as sig
    from delta_json where metric='sleep_total'
), cand as (
    select d.*,
           case metric when 'night_heart_rate' then 3 when 'heart_rate_variability' then 5 else 0.5 end as min_abs,
           case metric when 'night_heart_rate' then 15 when 'heart_rate_variability' then 60 else 100 end as max_vs_usual,
           case metric when 'night_heart_rate' then 15 when 'heart_rate_variability' then 70 else 150 end as max_dod
    from delta_json d where has_delta
), cand_eval as (
    select c.*,
           not ((metric='sleep_total' and base_avg>0 and today_v<base_avg/3)
                or delta_pct='NaN'::float8 or abs(delta_pct)>max_vs_usual
                or (prev_v>0 and abs((today_v-prev_v)/prev_v*100)>max_dod)
                or (metric<>'sleep_total' and not coalesce(prev_v>0,false))) as plausible,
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
               when st.n>=2 and st.n_autonomic>=1 then 'stress'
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
                           or (best_metric='night_heart_rate' and best_z<0)
                           or (best_metric='sleep_total' and best_z>0) then 'positive'
                         when abs(best_z)>=1.5 then 'warning' else 'info' end end as severity,
       case key when 'stress' then stress_metrics when 'sleep_debt' then jsonb_build_array(debt_sig)
                when 'single_deviation' then jsonb_build_array(best_dj) end as metrics,
       case when key='single_deviation' then case when best_z>0 then 'above_baseline' else 'below_baseline' end end as deviation,
       jsonb_build_object(
           'thresholds',jsonb_build_object('rhr_elevate_abs_bpm',5,'sleep_debt_h',6.5,'hrv_depressed_z',-1,
                                           'awake_fragmented_h',0.5,'stress_signals_required',2,
                                           'min_abs_z',1.0,'warning_abs_z',1.5,'min_present_days_sleep',9,'min_baseline_nights',7,'min_baseline_days_sleep',2,
                                           'min_fresh_baseline_nights',3,'night_hr_sd_floor_bpm',1,'stress_autonomic_signals_required',1),
           'stress',jsonb_build_object('fired',stress_n,'signals',stress_metrics),
           'sleep_debt',jsonb_build_object('today_h',debt_today,'fired',debt_fired),
           'deviation',jsonb_build_object('evaluated',evaluated,'rejected_implausible',rejected,
                                          'selected',best_metric,'candidates',candidates)) as steps
from verdict
{% endmacro %}
