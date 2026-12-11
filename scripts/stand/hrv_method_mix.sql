-- HRV method mix of readiness formula 5 (science audit D-6): which HRV observations may enter the night
-- series, by analytic_status / channel / method. READ-ONLY, counts only: no qty, no dates, no payloads.
--
-- Run (lead, on production; one tenant schema per run, see scripts/stand/README.md):
--   PGOPTIONS="-c default_transaction_read_only=on" psql "$DSN" -X -v ON_ERROR_STOP=1 -v schema=health -f scripts/stand/hrv_method_mix.sql
-- Optional: -v days=120 (look-back in days of the HRV date text; default 120).
--
-- The observation model below is semantic_hrv_observation_v1 over hrv_receipt_points_v1 as the Go reader
-- renders it (experiments/dbt_metrics ReadinessHRVObservationSQL); `formula5_class` repeats the filter of
-- readiness_night_vitals_v1 (`hrv_ok`) before the night window is applied:
--   eligible            analytic_status = 'eligible' (explicit sdnn, quality, unit and duplicates decided)
--   live_unattributed   unknown_method, live JSON receipt, ms, timestamp/interval, copies agree, first copy:
--                       counted as SDNN by formula 5 only (HealthKit has no other HRV type)
--   other_method        an explicit non-sdnn method (rmssd): must stay out; a non-zero count here is fine,
--                       it is excluded. What must be zero is other_method rows in the `entering` column.
--   not_entering        every other status (invalid_quality, unsupported_unit, time_precision,
--                       conflicting_duplicate, duplicate, unknown_method that fails the live rule)

\set ON_ERROR_STOP on
\pset pager off
\if :{?days}
\else
\set days 120
\endif
select set_config('search_path', :'schema', false) as search_path \gset

with obs as (
-- Keep the original date/offset for the Go compatibility paths. On analytic paths,
-- identical instants from the same source/method are one physical candidate.
with classified as (
    select p.*, coalesce(quality='ok' and qty>0,false) as writer_valid,
           coalesce(quality='ok' and qty between 4 and 300,false) as analytic_quality
    from (-- Match only the receipt referenced by the current winning metric point.
-- Receipts may contain several sources, duplicate samples or historical corrections.
with selected as (
    select p.date,p.source,p.qty,p.quality,p.units,p.origin,p.health_record_id,p.import_run_id,
           case when p.date ~ '(Z|[+-][0-9]{2}:?[0-9]{2})$'
                    and pg_input_is_valid(p.date,'timestamptz') then p.date::timestamptz end as recorded_at
    from (select * from metric_points where metric_name='heart_rate_variability' and substring(date,1,10) between to_char(current_date - :days, 'YYYY-MM-DD') and to_char(current_date + 1, 'YYYY-MM-DD')) p
    where p.metric_name='heart_rate_variability'
), receipts as (
    select h.id,h.automation_aggregation,h.content_type,
           case when h.content_type='apple-health-import; catalog=1' then h.payload end as xml_run,
           case when pg_input_is_valid(h.payload,'jsonb') then h.payload::jsonb end as body
    from health_records h
    where h.id in (select health_record_id from selected)
), members as (
    select r.id,m->>'units' as units,x->>'date' as date,coalesce(x->>'source','') as source,x
    from receipts r cross join lateral jsonb_array_elements(
        case when jsonb_typeof(r.body#>'{data,metrics}')='array' then r.body#>'{data,metrics}' end) metrics(m)
    cross join lateral jsonb_array_elements(case when jsonb_typeof(m->'data')='array' then m->'data' end) samples(x)
    where m->>'name'='heart_rate_variability'
), evidence as (
    select p.*,r.automation_aggregation,r.content_type as receipt_content_type,
           (p.origin='apple_health_xml' and p.import_run_id is not null and
            r.content_type='apple-health-import; catalog=1' and r.xml_run='import_run_id='||p.import_run_id::text) as catalog_xml,
           case when count(m.x) over identity=1 and m.units=p.units
                and jsonb_typeof(m.x->'qty')='number'
                and case when pg_input_is_valid(m.x->>'qty','real') then (m.x->>'qty')::real end=p.qty
                then m.x end as sample,
           row_number() over identity as ordinal
    from selected p left join receipts r on p.health_record_id=r.id
    left join members m on p.origin='live' and (m.id,m.date,m.source)=(r.id,p.date,p.source)
    window identity as (partition by p.date,p.source)
), decoded as (
    select e.*,case when sample ? 'method' and lower(sample->>'method') in ('sdnn','rmssd')
                         then lower(sample->>'method') end as named_method,
           case when sample->>'identifier'='HKQuantityTypeIdentifierHeartRateVariabilitySDNN'
                     then 'sdnn' end as hk_method,
           case when sample->>'end_at' ~ '(Z|[+-][0-9]{2}:?[0-9]{2})$'
                     and pg_input_is_valid(sample->>'end_at','timestamptz')
                then (sample->>'end_at')::timestamptz end as recorded_end,
           case when sample->>'start_at' ~ '(Z|[+-][0-9]{2}:?[0-9]{2})$'
                     and pg_input_is_valid(sample->>'start_at','timestamptz')
                then (sample->>'start_at')::timestamptz end as explicit_start
    from evidence e where ordinal=1
), classified as (
    select *, case when catalog_xml then 'sdnn'
                   when sample ? 'method' and named_method is null then 'unknown'
                   when sample ? 'identifier' and hk_method is null then 'unknown'
                   when hk_method is not null and named_method is not null and hk_method<>named_method then 'unknown'
                   else coalesce(hk_method,named_method,'unknown') end as method,
        case when lower(coalesce(automation_aggregation,'')) similar to '%(hour|day|minute)%' then 'bucket'
             when recorded_at is null or
                (sample ? 'start_at' and explicit_start is distinct from recorded_at) then 'unknown'
             when sample ? 'end_at' then case when recorded_end>recorded_at then 'interval' else 'unknown' end
             else 'timestamp' end as time_kind
    from decoded
)
select date,coalesce(source,'') as source,qty,quality,coalesce(units,'') as unit,method,
       case when catalog_xml then 'catalog_xml_sdnn' when method<>'unknown' then 'explicit_live_receipt' when origin='apple_health_xml' then 'apple_health_xml'
            else 'live_unattributed' end as channel,time_kind,recorded_at as start_at,
       case when time_kind='interval' then recorded_end end as end_at,
       coalesce(origin='live' and receipt_content_type in ('application/json','application/json; metrics-contract=2'),false) as live_contract_receipt
from classified) p
), points as (
    select p.*, substring(date,1,10) as writer_date,
           case when time_kind = 'interval' then tstzrange(start_at,end_at,'[)') end as measurement,
           case when time_kind='bucket' and end_at>start_at then tstzrange(start_at,end_at,'[)') end as bucket,
           count(*) filter (where analytic_quality and unit='ms') over (candidate) as copies,
           min(qty) filter (where analytic_quality and unit='ms') over (candidate) as min_qty,
           max(qty) filter (where analytic_quality and unit='ms') over (candidate) as max_qty,
           row_number() over (candidate order by (analytic_quality and unit='ms') desc nulls last, date) as ordinal
    from classified p
    window candidate as (partition by source, method, time_kind, start_at,
                            case when time_kind='interval' then end_at end,
                            case when start_at is null then date end)
)
select *, case when not analytic_quality then 'invalid_quality'
               when unit <> 'ms' then 'unsupported_unit'
               when method='unknown' then 'unknown_method'
               when method<>'sdnn' then 'other_method'
               when time_kind not in ('interval','timestamp') then 'time_precision'
               when min_qty <> max_qty then 'conflicting_duplicate'
               when ordinal > 1 then 'duplicate'
               else 'eligible' end as analytic_status
from points
)
select analytic_status, channel, method,
       case when analytic_status = 'eligible' then 'eligible'
            when analytic_status = 'unknown_method' and channel = 'live_unattributed' and unit = 'ms'
                 and live_contract_receipt and time_kind in ('timestamp', 'interval')
                 and min_qty = max_qty and ordinal = 1 then 'live_unattributed'
            when analytic_status = 'other_method' then 'other_method'
            else 'not_entering' end as formula5_class,
       (analytic_status = 'eligible'
        or (analytic_status = 'unknown_method' and channel = 'live_unattributed' and unit = 'ms'
            and live_contract_receipt and time_kind in ('timestamp', 'interval')
            and min_qty = max_qty and ordinal = 1)) as entering,
       count(*) as n
from obs
group by 1, 2, 3, 4, 5
order by 4, 1, 2, 3;
