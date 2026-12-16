-- trend_period_compare_v1: completed periods only, coverage rule, direction.
with pts as (
  select 'readiness' as metric, date '2031-03-10' - i as d,
         case when i < 7 then 70 + i % 2 else 60 + i % 2 end::float8 as v
  from generate_series(0, 13) i
  union all select 'readiness', date '2031-03-11', 0::float8
  union all select 'sleep_duration', date '2031-03-10' - i, 7.0::float8 from generate_series(1, 2) i
), r as (
  {{ trend_period_compare_v1(
       "select date '2031-03-10' as end_day, 7 as days, 0.5::float8 as sd_factor, 0.5::float8 as min_share, 4 as min_days",
       "select * from (values ('readiness', 0, 1::float8, 'above', 'below'), ('sleep_duration', 1, 0.5::float8, '', 'below')) p(metric, ord, min_delta, good, adverse)",
       "select * from pts") }}
)
select metric from r where metric = 'readiness' and (status <> 'better' or cur_days <> 7 or rank <> 1 or cur_from <> '2031-03-04')
union all select metric from r where metric = 'sleep_duration' and (status <> 'insufficient' or delta is not null or rank is not null)
