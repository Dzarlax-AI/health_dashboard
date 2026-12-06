{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- Limits and rank (design section 4.7). status:
--   card    - shown as a finding (rank 1.. by score, then finding_key)
--   line    - the chronic line under the cards (outside the limit, no rank)
--   omitted - passed the thresholds but did not fit
--   dropped - a positive trend on a day with an unfavourable finding (suppressed,
--             not an omission)
with scored as (
    select n.*, r.policy,
           bool_or(n.kind <> 'trend_positive') over (partition by n.input_hash) as any_unfavourable,
           row_number() over (
               partition by n.input_hash, n.novelty = 'chronic', n.kind = 'trend_positive'
               order by n.score desc, n.finding_key) as bucket_rn
    from {{ ref('insight_novelty_v1') }} n
    join {{ ref('insight_receipts_v1') }} r using (input_hash)
), statused as (
    select s.*,
           case when s.novelty = 'chronic'
                     then case when s.bucket_rn <= (s.policy->'limits'->>'chronic_lines')::int then 'line' else 'omitted' end
                when s.kind = 'trend_positive'
                     then case when s.any_unfavourable then 'dropped'
                               when s.bucket_rn <= (s.policy->'limits'->>'positive_cards')::int then 'card'
                               else 'omitted' end
                else case when s.bucket_rn <= (s.policy->'limits'->>'signal_cards')::int then 'card' else 'omitted' end
           end as status
    from scored s
)
select st.*,
       case when st.status = 'card'
            then row_number() over (partition by st.input_hash, st.status = 'card' order by st.score desc, st.finding_key) end as rank
from statused st
where st.status <> 'dropped'
