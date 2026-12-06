{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- One row per receipt, tile key and day, read only from the receipt. Series
-- items are [date, value] pairs. Items that are not a pair of a valid date and
-- a number are ignored (the worker must never fail a batch on one bad receipt);
-- a repeated day keeps the last item. A sleep night counts (usable) only when
-- the receipt lists it in sleep_nights, i.e. its comparison status is available.
with raw as (
    select r.input_hash, r.d, r.inputs, t.key, e.ord,
           case when jsonb_typeof(e.item) = 'array' and pg_input_is_valid(e.item->>0, 'date')
                then (e.item->>0)::date end as day,
           case when jsonb_typeof(e.item) = 'array' and jsonb_typeof(e.item->1) = 'number'
                then (e.item->>1)::float8 end as value
    from {{ ref('insight_receipts_v1') }} r
    cross join lateral jsonb_each(case when jsonb_typeof(r.inputs->'series') = 'object'
                                       then r.inputs->'series' else '{}'::jsonb end) t(key, arr)
    cross join lateral jsonb_array_elements(case when jsonb_typeof(t.arr) = 'array'
                                                 then t.arr else '[]'::jsonb end)
        with ordinality e(item, ord)
    where exists (select from jsonb_array_elements(r.policy->'monitor') m where m->>'key' = t.key)
      and t.key not in ('respiratory_rate', 'spo2')   -- night-window vitals come from night_points
    union all
    select r.input_hash, r.d, r.inputs, v.key, 0, v.day, v.value
    from {{ ref('insight_receipts_v1') }} r
    join {{ ref('insight_night_vitals_v1') }} v using (input_hash)
)
select distinct on (input_hash, key, day)
       input_hash, key, day, value,
       case when key = 'sleep_duration'
            then jsonb_typeof(inputs->'sleep_nights') = 'array'
                 and (inputs->'sleep_nights') ? to_char(day, 'YYYY-MM-DD')
            else true end as usable
from raw
where day is not null and value is not null and day <= d and day >= d - 60
order by input_hash, key, day, ord desc
