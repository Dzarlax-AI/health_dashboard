{% macro metric_insight(inputs, points) %}
-- Inputs are one homogeneous series of daily observations and one policy row.
-- Calendar arithmetic keeps gaps intact and avoids pairing unlike weekdays.
with policy as ({{ inputs }}),
source_points as ({{ points }}),
eligible as (
    select d, max(v) as v, count(*) as n
    from source_points cross join policy
    where d between as_of - 89 and as_of - (mode in ('daily','logged'))::int
    group by d
), ranked as (
    select *, row_number() over(order by d desc) as pos from eligible
), latest as (
    select d, v, mode, threshold::numeric as threshold
    from ranked cross join policy
    where pos=1 and n=1 and v is not null
      and mode in ('daily','regular','sparse','dates','logged')
      and (mode in ('sparse','dates') or d >= as_of - 1 - (mode in ('daily','logged'))::int)
), aligned as (
    -- Baseline excludes the candidate. Weekly comparisons include the candidate.
    select l.d-r.d as age, r.v
    from latest l join ranked r on r.d between l.d-28 and l.d
    where l.mode in ('daily','regular') and r.n=1 and r.v is not null
), baseline as (
    {{ metric_window('select age,v from aligned where age>0') }}
), matched as (
    select a.v as cur, b.v as prev, a.v::numeric-b.v::numeric as delta
    from aligned a join aligned b on b.age=a.age+7
    where a.age between 0 and 6
), movement as (
    select avg(cur) as recent, avg(prev) as previous, avg(delta) as change, count(*) as pairs,
           count(*) filter(where delta>0) as rises, count(*) filter(where delta<0) as falls
    from matched
), selected as (
    select l.*, b.low, b.high, m.recent, m.previous, p.d as prev_date, p.v as prev_value,
       case
       -- Event presence says nothing about severity or the days in between.
       when mode='dates' then case when p.n=1 and p.d<=l.d-7 then 'dates' else '' end
       when l.v>b.high and l.v::numeric-b.high::numeric>=threshold then 'high'
       when l.v<b.low and b.low::numeric-l.v::numeric>=threshold then 'low'
       when pairs>=5 and change>0 and change>=threshold and rises*3>=pairs*2 then 'up'
       when pairs>=5 and change<0 and -change>=threshold and falls*3>=pairs*2 then 'down'
       when p.n=1 and p.v is not null and (mode='sparse' or p.d>=l.d-7)
            and l.v<>p.v and abs(l.v::numeric-p.v::numeric)>=threshold then 'previous'
       else '' end as code
    from latest l cross join baseline b cross join movement m
    left join ranked p on p.pos=2
)
select code, to_char(d,'YYYY-MM-DD') as fact_date,
       case when code in ('up','down') then to_char(d-7,'YYYY-MM-DD')
            when code in ('previous','dates') then to_char(prev_date,'YYYY-MM-DD') else '' end as prior_date,
       case when code in ('up','down') then recent when mode='dates' then 0 else v end as value,
       case code when 'high' then high when 'low' then low
                 when 'previous' then prev_value when 'up' then previous when 'down' then previous else 0 end as prior,
       low, high
from selected
{% endmacro %}
