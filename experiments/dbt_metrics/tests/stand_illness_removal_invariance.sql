-- Remove each possible baseline date from both channels. Each case has
-- its own synthetic day. Compare scores after the prediction correction.
with policies(policy,idx) as (
    values ('majority',0),('joint-majority',1),('bounded-mad',2),
           ('matched-seven',3),('joint-seven',4)
), scenarios as (
    select policy, date '2026-01-01'+idx*100+sample*24+omit as day,
           sample,omit,key
    from policies cross join generate_series(0,2) sample
    cross join generate_series(0,23) omit
    cross join (values ('rhr'),('hrv')) c(key)
), inputs as (
    select policy,day,key,'one'::text as cohort,0::float8 as z,
           count(*)::int as n,
           case when key='rhr' then 56 else 41 end::float8 as observed,
           array_agg((day-j-6)::text order by j) as dates,
           array_agg((case when key='rhr' then 48+(j*3)%10 else 38+(j*5)%17 end)::float8 order by j) as vals
    from scenarios cross join generate_series(1,23) j
    where j<>omit and (sample=0 or (sample=1 and j%2=1) or (sample=2 and j<=8))
    group by policy,day,key
), scores as ({{ stand_illness_night_v1('inputs') }}),
adjusted as (
    select i.policy,i.key,s.sample,s.omit,
           (case when i.key='hrv' then -1 else 1 end)*a.candidate_z/
           (sqrt(1+pi()/(2*i.n))*i.n/(i.n-0.8)) as strength
    from inputs i join scenarios s using(day,key)
    left join scores a on a.day::date=i.day and a.key=i.key
)
select m.policy,m.key,m.sample,m.omit
from adjusted m join adjusted original using(policy,key,sample)
where original.omit=0 and (m.strength is null or m.strength>original.strength+1e-9)
