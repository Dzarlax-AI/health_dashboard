-- A single profile with a complete pair, stale history, missing partner
-- and only six adverse comparisons.
with sample as (
    select '2026-01-31'::date + n as day,n,k as key
    from generate_series(0,3) n cross join (values ('rhr'),('hrv')) keys(k)
    where not (n=2 and k='hrv')
), inputs as (
    select day,key,true as ch_night,true as ch_ok,10 as ch_n,
           case when key='rhr' then 62 else 40 end::float8 as ch_today,
           array(select (day-i-case when n=1 then 10 else 0 end)::text from generate_series(7,16) i) as ch_dates,
           array(select case when key='hrv' then 50 when n=3 and i>6 then 65 else 60 end::float8
                 from generate_series(1,10) i) as ch_vals
    from sample
), results as ({{ illness_joint_seven_v1('inputs') }})
select day from (select distinct day from sample) s left join results using(day)
where joint is null or abs(joint-case when day=date '2026-01-31' then 2/(sqrt(1+pi()/20)*10/9.2) else 0 end)>1e-10
