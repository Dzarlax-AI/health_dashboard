-- Same channel counts, different overlap. Both channels must be fresh.
with examples as (
    select date '2026-02-01'+k as day, k, key,
           case when k<3 then 'matched-seven' else 'joint-seven' end as policy
    from generate_series(0,5) k cross join (values ('rhr'),('hrv')) c(key)
    where k<>5 or key='rhr'
), inputs as (
    select e.*, 'one'::text as cohort, 10 as n, 2::float8 as z,
           case when key='rhr' then 53 else 40 end::float8 as observed,
           array(select (day-j-case when key='rhr' then 0
                                    when k in (1,3) then 4
                                    when k in (2,4) then 10 else 3 end)::text
                 from generate_series(7,16) j) as dates,
           array_fill(50::float8,array[10]) as vals
    from examples e
), scores as ({{ stand_illness_night_v1('inputs') }})
select e.day,e.key from examples e left join scores s on e.day=s.day::date and e.key=s.key
group by e.day,e.key,e.k
having count(*)<>1 or bool_or(s.candidate_z is null
    or (e.k in (0,3) and s.candidate_z*case when e.key='rhr' then 1 else -1 end < 1)
    or (e.k not in (0,3) and s.candidate_z<>0))
