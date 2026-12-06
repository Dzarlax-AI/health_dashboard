{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- Findings already delivered in the lookback window, read from the receipt
-- (shown[] = {date, finding_key, direction, kind}). Today's delivery is never a
-- receipt input; see the design (section 3).
select r.input_hash, r.d,
       (e.item->>'date')::date as day, e.item->>'finding_key' as finding_key,
       e.item->>'direction' as direction, e.item->>'kind' as kind
from {{ ref('insight_receipts_v1') }} r
cross join lateral jsonb_array_elements(case when jsonb_typeof(r.inputs->'shown') = 'array'
                                             then r.inputs->'shown' else '[]'::jsonb end) e(item)
where jsonb_typeof(e.item) = 'object'
  and case when pg_input_is_valid(e.item->>'date', 'date')
           then (e.item->>'date')::date between r.d - (r.policy->'novelty'->>'lookback_days')::int and r.d - 1
           else false end
  and e.item->>'finding_key' is not null
