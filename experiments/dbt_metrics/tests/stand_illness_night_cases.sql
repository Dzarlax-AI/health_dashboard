-- Synthetic observations. No tenant tables or production profiles.
with cases(day,key,cohort,policy,z,n,observed,expected) as (
    values
    ('2026-04-01'::date,'rhr','a','control',2::float8,14,52::float8,2::float8),
    ('2026-04-02','rhr','a','pair',3,14,53,2),
    ('2026-04-03','rhr','b','pair',3,14,53,null),
    ('2026-04-05','rhr','b','pair',3,14,53,null),
    ('2026-04-06','rhr','b','min14',2,13,52,null),
    ('2026-04-07','rhr','b','min14',2,14,52,2),
    ('2026-04-08','rhr','b','leave-one',2,7,52,null),
    ('2026-04-09','rhr','b','leave-one',2,14,52,
      2*(sqrt(1+pi()/28)*14/13.2)/(sqrt(1+pi()/26)*13/12.2)),
    ('2026-04-01','hrv','a','control',-2,14,40,-2),
    ('2026-04-02','hrv','a','min14-pair',-3,14,35,-2),
    ('2026-04-03','hrv','a','leave-one',-3,14,45,
       ln(45::float8/50)/ln(1.05::float8)*(sqrt(1+pi()/28)*14/13.2)/(sqrt(1+pi()/26)*13/12.2))
), inputs as (
    select c.*,array(select (day-i)::text from generate_series(7,n+6) i) as dates,
           array_fill(50::float8,array[n]) as vals
    from cases c
), results as ({{ stand_illness_night_v1('inputs') }})
select day,key from cases full join (select day::date,key,candidate_z,true as present from results) results using(day,key)
group by day,key,expected
having count(*)<>1 or bool_or(results.present is null or cases.policy is null or results.candidate_z is null and expected is not null
    or results.candidate_z is not null and expected is null
    or abs(results.candidate_z-expected)>1e-9)
