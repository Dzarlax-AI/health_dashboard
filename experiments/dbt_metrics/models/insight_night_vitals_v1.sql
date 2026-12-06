{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- Overnight means of the vitals that insight_day reads over the main-sleep
-- night window (respiratory rate, SpO2). Go only snapshots the raw ok-quality
-- points inside each night window into the receipt (night_points: key ->
-- [[wake_date, value], ...]); the mean per night is calculated here, so the
-- result stays a pure function of the receipt. A night without points yields
-- no row. Items that are not a pair of a valid date and a number are ignored.
with raw as (
    select r.input_hash, t.key,
           case when jsonb_typeof(e.item) = 'array' and pg_input_is_valid(e.item->>0, 'date')
                then (e.item->>0)::date end as day,
           case when jsonb_typeof(e.item) = 'array' and jsonb_typeof(e.item->1) = 'number'
                then (e.item->>1)::float8 end as value
    from {{ ref('insight_receipts_v1') }} r
    cross join lateral jsonb_each(case when jsonb_typeof(r.inputs->'night_points') = 'object'
                                       then r.inputs->'night_points' else '{}'::jsonb end) t(key, arr)
    cross join lateral jsonb_array_elements(case when jsonb_typeof(t.arr) = 'array'
                                                 then t.arr else '[]'::jsonb end) e(item)
    where t.key in ('respiratory_rate', 'spo2')
)
select input_hash, key, day, avg(value) as value
from raw
where day is not null and value is not null
group by input_hash, key, day
