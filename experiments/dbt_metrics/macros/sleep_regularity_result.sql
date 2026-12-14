{% macro sleep_regularity_result() %}
with totals as (
    select profile, capture, observed_at::date as day, source, preferred_source, sum(qty order by qty) as hours
    from segments where metric_name = 'sleep_total' group by 1,2,3,4,5
), ranked as (
    select *, row_number() over (partition by profile,capture,day order by
        coalesce(source=preferred_source and preferred_source<>'' and hours>1,false) desc,
        ((source like '%Apple Watch%' or source like '%Ultra%') and hours > 1) desc, hours desc, source collate "C") as preference
    from totals where hours>0 and hours<>'NaN'::float8
), winners as (
    select profile,capture,day,source
    from ranked where preference = 1
), intervals as (
    select s.profile,s.capture,s.days,s.anchor, date_trunc('minute',s.observed_at) as start_at,
           case when s.qty<'Infinity'::float8 then date_trunc('minute',s.observed_at)
               + floor(s.qty*60+0.5) * interval '1 minute' end as end_at
    from segments s left join winners w on (w.profile,w.capture,w.day) = (s.profile,s.capture,s.observed_at::date)
    where coalesce(w.source,'')='' or w.source=s.source
), masks as (
    select profile,capture,days,anchor,midnight::date as day,
           range_agg(int4range(greatest(0,extract(epoch from start_at-midnight)/60)::int,
                               least(1440,extract(epoch from end_at-midnight)/60)::int)) as mask
    from intervals
    cross join lateral generate_series(date_trunc('day',start_at),end_at-interval '1 minute', interval '1 day') d(midnight)
    where end_at>start_at
    group by 1,2,3,4,5
), bounded as (
    -- Calendar window of the `days` completed local days before the anchor.
    -- The anchor day itself is unfinished and would compare a partial mask.
    -- Count union minutes so overlapping stage and total records count once.
    -- Retain v2 semantics when replaying historical receipts.
    select m.* from masks m join captures c using(profile,capture)
    where m.day >= m.anchor - m.days and m.day < m.anchor
      and (c.formula_version=2 or
           (select sum(upper(r)-lower(r)) from unnest(m.mask) as d(r)) >= 60 * {{ sleep_plausible_min_hours() }})
), pairs as (
    -- Only calendar-adjacent days compare; a day without any observation is
    -- unknown, not awake, so it breaks the chain instead of being skipped.
    select m.profile,m.capture,m.mask,p.mask as prior
    from bounded m left join bounded p
      on (p.profile,p.capture,p.day) = (m.profile,m.capture,m.day-1)
), results as (
    select profile,capture,count(*)::int as nights,count(prior)::int as pairs,
           coalesce(sum((select coalesce(sum(upper(r)-lower(r)),0) from unnest((mask-prior)+(prior-mask)) as d(r))) filter(where prior is not null),0) as mismatches
    from pairs group by 1,2
)
select c.profile,c.capture,coalesce(r.nights,0) as nights,
       case when coalesce(nights,0)<7 or pairs<6 or pairs is null then 'insufficient_days' else 'available' end as status,
       case when nights>=7 and pairs>=6 then 200*(1-mismatches::float8/(pairs*1440))-100 end as sri
from captures c
left join results r using(profile,capture)
{% endmacro %}
