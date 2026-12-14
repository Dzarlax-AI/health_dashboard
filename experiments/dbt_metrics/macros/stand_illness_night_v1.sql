{% macro stand_illness_night_v1(inputs) %}
-- Offline sensitivity only. One usable night per day and channel, with
-- the actual dated values of its cohort in the D-29..D-7 baseline.
-- Keep the measured channel and original z apart from the experimental
-- decision input. Zero support must not be displayed as a normal reading.
-- illness_channels_v2 applies the final prediction spread once.
with nights as (
    select i.*, case when key='hrv' then -1 else 1 end as direction,
           sqrt(1+pi()/(2*n))*n/(n-0.8) as spread,
           (select count(*) from unnest(dates) d where d::date between day-14 and day-1) as fresh
    from {{ inputs }} i
), matched as (
    -- A reference date supports a joint change only if both measurements
    -- moved adversely relative to that same date. No interpolation.
    select h.day, (array_agg(least((h.observed-a.x)/h.spread,
         (ln(b.x)-ln(v.observed))/ln(1.05::float8)/v.spread)
         order by least((h.observed-a.x)/h.spread,
         (ln(b.x)-ln(v.observed))/ln(1.05::float8)/v.spread) desc))[7] as strength
    from nights h join nights v on h.day=v.day and h.key='rhr' and v.key='hrv'
    cross join lateral unnest(h.dates,h.vals) a(dt,x)
    cross join lateral unnest(v.dates,v.vals) b(dt,x)
    where h.policy='matched-seven' and a.dt=b.dt and h.fresh>=3 and v.fresh>=3
    group by h.day
), margins as (
    -- Positive means the observation is more adverse than that reference
    -- night. Missing dates never vote. HRV uses the original log scale.
    select i.day,i.key,i.policy,i.n,i.direction,i.spread,
           case when i.key='hrv' then ln(1.05::float8) else 1 end as spread_floor,
           array_agg(m.delta order by m.delta) as sorted
    from nights i cross join lateral unnest(i.vals) v(x)
    cross join lateral (select case when i.key='hrv' then ln(v.x)-ln(i.observed)
                                   else i.observed-v.x end as delta) m
    where i.policy in ('majority','joint-majority','bounded-mad','joint-seven')
    group by i.day,i.key,i.policy,i.n,i.direction,i.spread
), bounds as (
    -- In the 23-slot calendar the median is the 12th order statistic.
    -- For n>=12 its possible range is [x[n-11],x[12]].
    select m.*, sorted[n-11] as lo, sorted[12] as hi
    from margins m
), calendar as (
    select b.day,b.key,case when policy='joint-seven' then greatest(0,sorted[n-6])/spread_floor
        when b.n<12 then 0::float8
        when policy='bounded-mad' then greatest(0,lo) /
          greatest(spread_floor,1.4826*(
             select max_dist from (
                select greatest(abs(x-lo),abs(x-hi)) as max_dist from unnest(sorted) x
             ) distances order by max_dist offset 11 limit 1
          ))
        else greatest(0,lo)/spread_floor end / b.spread as strength
    from bounds b
), samples as (
    select i.day,i.key,omit.dt as excluded,v.dt,
           case when i.key='hrv' then ln(v.x) else v.x end as x
    from nights i
    cross join lateral unnest(i.dates) omit(dt)
    cross join lateral unnest(i.dates,i.vals) v(dt,x)
    where i.policy='leave-one' and i.direction*i.z>0 and v.dt<>omit.dt
), centers as (
    select day,key,excluded,percentile_cont(0.5) within group(order by x) as center
    from samples group by day,key,excluded
    having count(*)>=7 and count(*) filter(where dt::date between day-14 and day-1)>=3
), deviations as (
    select day,key,excluded,center,
           greatest(case when key='hrv' then ln(1.05::float8) else 1 end,
             1.4826*percentile_cont(0.5) within group(order by abs(x-center))) as mad
    from samples join centers using(day,key,excluded)
    group by day,key,excluded,center
), robust as (
    select i.day,i.key,count(*) as valid,
           min(i.direction*((case when i.key='hrv' then ln(i.observed) else i.observed end)-d.center)
             /d.mad/(sqrt(1+pi()/(2*(i.n-1)))*(i.n-1)/(i.n-1.8))) as weakest
    from nights i join deviations d using(day,key)
    group by i.day,i.key
)
select i.day::text,i.key,i.observed,i.z as original_z,
    case when i.policy in ('joint','joint-majority','joint-seven') and i.fresh<3 then 0::float8
         when i.policy='matched-seven' then i.direction*i.spread*greatest(0,coalesce(matched.strength,0))
         when i.policy='joint' then i.direction*i.spread*greatest(0,
              least(i.direction*i.z/i.spread,case when sibling.fresh>=3 then sibling.direction*sibling.z/sibling.spread else 0 end))
         when i.policy in ('majority','bounded-mad') then i.direction*i.spread*own.strength
         when i.policy in ('joint-majority','joint-seven') then i.direction*i.spread*least(own.strength,
              case when sibling.fresh>=3 then partner.strength else 0 end)
         when i.policy in ('min14','min14-pair') and i.n<14 then null
         when i.policy in ('control','min14') or i.direction*i.z<=0 then i.z
         when i.policy='leave-one' and r.valid=i.n then
             i.direction*greatest(0,least(i.direction*i.z/i.spread,r.weakest))*i.spread
         when i.policy in ('pair','min14-pair') and prev.fresh>=3
              and (i.policy='pair' or prev.n>=14) then
             i.direction*greatest(0,least(i.direction*i.z/i.spread,i.direction*prev.z/prev.spread))*i.spread
    end as candidate_z
from nights i
left join nights prev on prev.day=i.day-1 and prev.key=i.key and prev.cohort=i.cohort
left join robust r on r.day=i.day and r.key=i.key
left join nights sibling on sibling.day=i.day and sibling.key<>i.key
left join matched on matched.day=i.day
left join calendar own on own.day=i.day and own.key=i.key
left join calendar partner on partner.day=sibling.day and partner.key=sibling.key
{% endmacro %}
