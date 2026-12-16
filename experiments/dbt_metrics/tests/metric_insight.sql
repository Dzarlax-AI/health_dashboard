with sample as (
 select date '2030-04-01'-i as d, case when i=0 then 0 else 10 end::float8 as v
 from generate_series(0,28) i
), regular as (
 {{ metric_insight("select date '2030-04-01' as as_of, 'regular' as mode, 2 as threshold","select * from sample") }}
), daily as (
 {{ metric_insight("select date '2030-04-01' as as_of, 'daily' as mode, 2 as threshold","select * from sample") }}
),
events as (
 {{ metric_insight("select date '2030-04-01' as as_of, 'dates' as mode, 0 as threshold","select * from sample where d in (date '2030-04-01',date '2030-03-20')") }}
), sparse as (
 {{ metric_insight("select date '2030-04-01' as as_of, 'sparse' as mode, 2 as threshold","select * from sample") }}
)
select 'regular' where (select code from regular) is distinct from 'low'
union all select 'daily' where (select code from daily) is distinct from ''
union all select 'events' where (select code from events) is distinct from 'dates'
union all select 'sparse' where (select code from sparse) is distinct from 'previous'
