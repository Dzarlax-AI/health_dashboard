-- One series per policy. An omitted date cannot increase calendar support.
with policies(policy,offset_days) as (
    values ('joint',0),('majority',10),('joint-majority',20),('bounded-mad',30)
), examples as (
    select policy, date '2026-05-01'+k+offset_days as day, k, key,
           case k when 0 then 23 when 1 then 12 when 2 then 11 else 14 end as n
    from policies cross join generate_series(0,5) k
    cross join (values ('rhr'),('hrv')) c(key)
    where k<>3 or key='rhr'
), inputs as (
    select e.*, 'one'::text as cohort,
           case when key='rhr' then 53 else 40 end::float8 as observed,
           case when key='rhr' then 3 else -2 end::float8 as z,
           array(select (day-j)::text from generate_series(
               case when k=4 and key='hrv' then 16 else 7 end,
               case when k=4 and key='hrv' then 15 else 6 end+n) j) as dates,
           array(select case when k=5 and j<=3 then 54 else 50 end::float8
                 from generate_series(1,n) j) as vals
    from examples e
), scores as (
    select * from ({{ stand_illness_night_v1('inputs') }}) s
), checked as (
    select i.*,s.observed as returned_value,s.original_z,s.candidate_z,case when i.key='rhr' then 1 else -1 end*s.candidate_z as adverse
    from inputs i left join scores s on i.day=s.day::date and i.key=s.key
)
select day,key,policy from checked
where observed is distinct from returned_value or original_z is distinct from z
   or candidate_z is null or adverse<0
   or (k in (0,1) and adverse<1)
   or (k=2 and policy<>'joint' and adverse<>0)
   or (k in (3,4) and key='rhr' and policy in ('joint','joint-majority') and adverse<>0)
   or (k=5 and key='rhr' and policy<>'joint' and adverse<>0)
