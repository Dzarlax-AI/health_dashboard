-- Retrospective comparisons on measured nights only. No imputation.
with nights as materialized (
 select wake_date::date d,source,source_epoch,algorithm_version,duration_hours h
 from completed_night_sleep where capture_completeness='complete' and duration_assessment='plausible'
 and finalization_state='final' and claim_eligibility='eligible'
), series as (
 select n.*,r.med,r.mad,r.cv,r.sd,r.n14,r.n3,r.short3
 from nights n cross join lateral (
  with hist as (
    select p.h,n.d-p.d age from nights p where p.d between n.d-30 and n.d
    and (p.source,p.source_epoch,p.algorithm_version)=(n.source,n.source_epoch,n.algorithm_version)
  ), center as (
    select percentile_cont(0.5) within group(order by h) med from hist where age>0 having count(*)>=7
  )
  select max(med) med,1.4826*percentile_cont(0.5) within group(order by abs(h-med)) filter(where age>0) mad,
    stddev_pop(h) filter(where age<7)/nullif(avg(h) filter(where age<7),0) cv,
    stddev_pop(h) filter(where age<14) sd,count(*) filter(where age<14) n14,
    count(*) filter(where age<3) n3,count(*) filter(where age<3 and h<6.5) short3
  from hist cross join center
 ) r where n.d between :'start'::date-3 and :'end'::date and r.med is not null
), flags as (
 select *,count(*) over w n4,sum((h<=med-0.5)::int) over w fixed4,
 sum((h<=med-greatest(0.5,mad))::int) over w scaled4
 from series window w as (partition by source,source_epoch,algorithm_version order by d range between interval '3 days' preceding and current row)
)
select 'variation',count(*) filter(where n14=14),count(*) filter(where n14=14 and cv>0.15),
 count(*) filter(where n14=14 and sd>1.5),
 'short',count(*) filter(where n3=3),count(*) filter(where n3=3 and h<6.5),count(*) filter(where n3=3 and short3>=2),
 'repeat',count(*) filter(where n4=4),count(*) filter(where n4=4 and fixed4>=3),count(*) filter(where n4=4 and scaled4>=3)
from flags where d>=:'start'::date;

with b as (
 select wake_date,balance_hours,
 sum((p->>'DeltaHours')::float8) as old_sum,
 sum(least(1.5,(p->>'DeltaHours')::float8)) filter(where p->>'DeltaHours' is not null) as capped
 from sleep_duration_balance_snapshot cross join lateral jsonb_array_elements(periods::jsonb) p
 where wake_date between :'start' and :'end' and balance_hours is not null group by 1,2
)
select 'balance',count(*),count(*) filter(where abs(old_sum-balance_hours)<0.00001),
 count(*) filter(where old_sum>capped+0.00001),count(*) filter(where old_sum>=0 and capped<0) from b;

with obs as (
 select date::date d,sleep_total t,sleep_awake a,sleep_deep deep,sleep_rem rem,
 sleep_total/nullif(sleep_total+sleep_awake,0) eff,
 coalesce((select goal_hours from sleep_goal where effective_date<=s.date order by effective_date desc limit 1),7) goal
 from daily_scores s where sleep_total>0 and sleep_awake>=0 and date<=:'end'
), pairs as (
 select o.*,b.usual,avg(a) over w awake3,count(*) over w n3
 from obs o cross join lateral (select percentile_cont(0.5) within group(order by a) usual
 from obs p where p.d between o.d-30 and o.d-1 having count(*)>=10) b
 window w as (order by d range between interval '2 days' preceding and current row)
)
select 'awake',count(*) filter(where n3=3),count(*) filter(where n3=3 and awake3<0.5),
 count(*) filter(where n3=3 and awake3<usual),'efficiency',count(*),count(*)filter(where eff>=0.85),count(*)filter(where eff>=0.90)
from pairs where d>=:'start'::date;

-- Join only timely, unambiguous responses. A binary outcome avoids assigning
-- arbitrary intervals to ordinal answers. Hold all other inputs fixed.
with inputs as (
 select s.date, sleep_total total_hours, sleep_deep deep_hours, sleep_rem rem_hours,
 sleep_awake awake_hours,coalesce((select goal_hours from sleep_goal where effective_date<=s.date
 order by effective_date desc limit 1),7) sleep_need_hours,
 'final'::text evidence_confidence,'ok'::text evidence_freshness,true evidence_present,
 c.good
 from daily_scores s join (
   select date,min((answer in ('great','ok'))::int) good from subjective_checkins
   where status='answered' and answer in ('great','ok','meh','sick')
   group by date having count(distinct answer)=1
 ) c using(date)
 where s.date between :'start' and :'end' and sleep_total>0 and sleep_awake>=0 and sleep_rem>=0 and sleep_deep>=0
), quality as ({{ quality }})
select 'factors',count(*),sum(good),round(corr(good,duration_factor)::numeric,3),
 round(corr(good,duration_factor*continuity_factor)::numeric,3),
 round(corr(good,duration_factor*structure_factor)::numeric,3),
 round(corr(good,duration_factor*continuity_factor*structure_factor)::numeric,3)
from quality;

with latest as (
 select distinct on(decision_key) decision_key,inputs from hdbt_decision_inputs
 where metric='sleep_architecture_day' and formula_version=1 and decision_key between :'start' and :'end'
 order by decision_key,captured_at desc,input_hash
), daily as (
 select j.decision_key,v.* from latest j cross join lateral (
   with segments as (
     select r.*,p.ordinal,j.inputs->>'preferred' as preferred
     from jsonb_array_elements(j.inputs->'segments') with ordinality p(item,ordinal)
     cross join lateral jsonb_to_record(p.item) r(day text,source text,metric text,start_ns bigint,end_ns bigint,hours float8)
     where r.day=j.decision_key
   )
   select * from ({{ bouts }}) result
 ) v
)
select 'bouts',count(*),sum(explicit_bouts),sum(gaps),sum(long_bouts),
 count(*) filter(where explicit_bouts+gaps<>long_bouts) from daily where eligible;

with mornings as (
 select distinct on(local_date) local_date,delivery_key,decision_id,context,prepared_at
 from report_history where kind='morning' and not is_preview and local_date between :'start' and :'end'
 order by local_date,revision,prepared_at
)
select 'reports',count(*),count(*)filter(where status='sent'),
 count(*)filter(where context->>'date'=local_date),
 count(*)filter(where context->>'date'<local_date),count(*)filter(where context->>'date'>local_date),
 count(*)filter(where context->'decision'->>'id'=decision_id::text),
 count(*)filter(where context->'sleep'->>'date'>local_date),
 count(*)filter(where context->'readiness_serving'->>'status' is distinct from context->'guidance_basis'->>'readiness_status')
from mornings left join notification_deliveries using(delivery_key);
