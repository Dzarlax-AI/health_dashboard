{% macro grid_hourly_measured_v1(step_hours, hours, hr_points, ingest, tz) %}
-- Measured layer of the unified grid, rule 1: one row per tenant-local wall
-- hour that has any activity or heart-rate data. Every value is taken from the
-- exact rows the daily totals already add up, so the hours of a day sum to
-- daily_scores: steps from the physical step hours (one source per physical
-- hour), active energy and exercise from the one source the daily preferred
-- sum picks for that day (watch, then iPhone, then the largest), heart rate
-- from one source per hour (watch first, then most samples). Nothing is filled
-- in: an hour without data has no row.
with steps as (
    select substring(hour,1,10) as date, substring(hour,12,2)::int as local_hour,
           min(case when utc_offset ~ '^[+-][0-9]{4}$' then (hour||':00 '||utc_offset)::timestamptz end) as hour_utc,
           sum(avg_val::float8) as steps,
           (array_agg(source order by avg_val desc, source collate "C"))[1] as steps_source
    from {{ step_hours }}
    group by substring(hour,1,10), substring(hour,12,2)
), source_rank as (
    select metric_name, hour, source, avg_val::float8 as avg_val, sample_count,
           case ({{ device_kind_v1('source') }}) when 'watch' then 1 when 'phone' then 2 else 3 end as rank
    from {{ hours }}
    where metric_name in ('active_energy','apple_exercise_time','heart_rate')
), day_sources as (
    select distinct on (metric_name, date) metric_name, date, source
    from (select metric_name, substring(hour,1,10) as date, source, min(rank) as rank, sum(avg_val) as total
          from source_rank where metric_name <> 'heart_rate'
          group by metric_name, substring(hour,1,10), source) totals
    order by metric_name, date, rank, total desc, source collate "C"
), sums as (
    select substring(r.hour,1,10) as date, substring(r.hour,12,2)::int as local_hour,
           sum(r.avg_val) filter (where r.metric_name='active_energy') as active_kcal,
           max(r.source) filter (where r.metric_name='active_energy') as kcal_source,
           sum(r.avg_val) filter (where r.metric_name='apple_exercise_time') as exercise_min
    from source_rank r
    join day_sources d on d.metric_name=r.metric_name and d.date=substring(r.hour,1,10) and d.source=r.source
    group by substring(r.hour,1,10), substring(r.hour,12,2)
), heart as (
    select distinct on (hour) substring(hour,1,10) as date, substring(hour,12,2)::int as local_hour,
           avg_val*sample_count as hr_sum, sample_count as hr_n, source as hr_source
    from source_rank where metric_name='heart_rate'
    order by hour, rank, sample_count desc, source collate "C"
), slots as (
    select substring(date,1,10) as date, substring(date,12,2)::int as local_hour,
           count(distinct substring(date,15,2)::int/5)::smallint as hr_slots
    from {{ hr_points }}
    where qty > 0 and quality = 'ok'
    group by substring(date,1,10), substring(date,12,2)
), present as (
    select substring(hour,1,10) as date, substring(hour,12,2)::int as local_hour,
           bool_or(({{ device_kind_v1('source') }})='watch') as watch,
           bool_or(({{ device_kind_v1('source') }})='phone') as phone
    -- The device kind (device_kind_v1) normalizes unicode spaces itself.
    from (select hour, source from {{ step_hours }} union all select hour, source from source_rank) s
    group by substring(hour,1,10), substring(hour,12,2)
), ingestion as (
    select date, case when bool_and(origin='apple_health_xml') then 'xml_import' else 'sync' end as ingestion
    from {{ ingest }} group by date
), keys as (
    select date, local_hour from steps union select date, local_hour from sums
    union select date, local_hour from heart
)
select k.date, k.local_hour::smallint as local_hour,
       coalesce(s.hour_utc, ((k.date||' '||lpad(k.local_hour::text,2,'0')||':00:00')::timestamp at time zone {{ tz }})) as hour_utc,
       s.steps::real as steps, s.steps_source,
       a.active_kcal::real as active_kcal, a.kcal_source, a.exercise_min::real as exercise_min,
       h.hr_sum, coalesce(h.hr_n,0)::integer as hr_n, coalesce(sl.hr_slots,0)::smallint as hr_slots,
       case when p.watch and p.phone then 'watch_and_phone' when p.watch then 'watch_only'
            when p.phone then 'phone_only' else 'other' end as source_mode,
       coalesce(i.ingestion,'sync') as ingestion,
       1 as rule_version
from keys k
left join steps s using (date, local_hour)
left join sums a using (date, local_hour)
left join heart h using (date, local_hour)
left join slots sl using (date, local_hour)
left join present p using (date, local_hour)
left join ingestion i using (date)
{% endmacro %}
