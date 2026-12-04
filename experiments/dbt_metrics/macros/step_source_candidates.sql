{% macro step_source_candidates(points, cached, ordered_steps=false) %}
with step_input as (select * from {{ points }}), wall_cache as (select * from {{ cached }}),
incomplete as ({{ incomplete_step_hours('step_input','wall_cache', ordered_steps) }}),
ambiguous as ({{ ambiguous_step_hours('step_input') }}),
frozen_cache as (select c.* from wall_cache c join incomplete i using(hour)),
repairs as ({{ reconciled_step_alias_cells('step_input','frozen_cache', ordered_steps) }}),
held_cache as (
    select c.hour,c.source,c.avg_val,c.min_val,c.max_val from frozen_cache c
    where not exists(select from repairs r where (r.hour,r.source)=(c.hour,c.source))
    union all
    select hour,source,avg_val,min_val,max_val from repairs where avg_val is not null
), uncached_wall_points as (
    select 'step_count'::text as metric_name,p.* from step_input p
    join ambiguous a on a.hour=substring(p.date,1,13)||':00'
    where not exists(select from held_cache c where c.hour=a.hour)
), uncached_wall_rows as ({{ step_wall_rows('uncached_wall_points', ordered_steps) }}),
minutes as (
    select substring(date,1,16) as minute,substring(date,21,5) as utc_offset,source,grain,
           case when grain='legacy_live' then max(qty) else sum(qty::float8{% if ordered_steps %} order by date collate "C"{% endif %}) end as quantity,
           min(qty) as lo,max(qty) as hi
    from step_input where counted and not exists(select from ambiguous a where a.hour=substring(step_input.date,1,13)||':00')
      and quality='ok' and (qty>0 or (qty=0 and grain='hour_sum'))
    group by substring(date,1,16),substring(date,21,5),source,grain
), grains as (
    select substring(minute,1,13)||':00' as hour,utc_offset,source,grain,
           sum(quantity{% if ordered_steps %} order by minute collate "C"{% endif %}) as avg_val,min(lo) as min_val,max(hi) as max_val
    from minutes group by substring(minute,1,13),utc_offset,source,grain
), physical_grains as (
    -- Two offset spellings of the same local-hour start on one label date are
    -- one measurement interval. Distinct observations of a source and grain are
    -- added across spellings; renderings of one observation (same source,
    -- grain, qty and instant) were already left uncounted by the point inputs.
    select physical_hour,source,grain,
           (array_agg(hour order by (utc_offset='+0000'),hour collate "C",utc_offset collate "C"))[1] as hour,
           (array_agg(utc_offset order by (utc_offset='+0000'),hour collate "C",utc_offset collate "C"))[1] as utc_offset,
           sum(avg_val{% if ordered_steps %} order by hour collate "C",utc_offset collate "C"{% endif %}) as avg_val,
           min(min_val) as min_val,max(max_val) as max_val
    from (select g.*,{{ step_physical_hour('g.hour','g.utc_offset') }} as physical_hour from grains g) grains
    where not exists (select from held_cache c where c.hour=grains.hour)
    group by physical_hour,source,grain
), sources as (
    select distinct on(physical_hour,source) hour,utc_offset,source,avg_val,min_val,max_val
    from physical_grains
    order by physical_hour,source,(grain='hour_sum') desc,(grain='legacy_live') desc
), candidates as (
    select * from sources union all
    select hour,''::text,source,avg_val,min_val,max_val from uncached_wall_rows union all
    select c.hour,''::text,c.source,c.avg_val,c.min_val,c.max_val
    from held_cache c
)
select * from candidates
{% endmacro %}
