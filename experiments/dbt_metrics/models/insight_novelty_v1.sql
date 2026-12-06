{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- Novelty and score (design section 4.6, 4.7). The novelty key is
-- (finding_key, direction); only delivered revisions count (shown[] of the
-- receipt). streak = delivered days in a row immediately before the receipt day.
select c.*, r.d, s.streak, cd.in_cooldown,
       case when s.streak >= (r.policy->'novelty'->>'chronic_streak')::int and not c.safety then 'chronic'
            when s.streak >= 1 then 'repeat'
            when cd.in_cooldown then 'repeat'
            else 'new' end as novelty,
       (case when c.safety then 1000 else 0 end)
         + c.severity * case when s.streak >= (r.policy->'novelty'->>'chronic_streak')::int and not c.safety
                             then (r.policy->'novelty'->>'weight_chronic')::float8
                             when s.streak >= 1 or cd.in_cooldown then (r.policy->'novelty'->>'weight_repeat')::float8
                             else (r.policy->'novelty'->>'weight_new')::float8 end as score
from {{ ref('insight_candidates_v1') }} c
join {{ ref('insight_receipts_v1') }} r using (input_hash)
cross join lateral (
    select coalesce(min(k), 15) - 1 as streak
    from generate_series(1, 15) k
    where not exists (select from {{ ref('insight_shown_v1') }} sh
                      where sh.input_hash = c.input_hash and sh.finding_key = c.finding_key
                        and sh.direction is not distinct from c.direction and sh.day = r.d - k)
) s
cross join lateral (
    select exists (select from {{ ref('insight_shown_v1') }} sh
                   where sh.input_hash = c.input_hash and sh.finding_key = c.finding_key
                     and sh.direction is not distinct from c.direction
                     and sh.day between r.d - (r.policy->'novelty'->>'cooldown_days')::int and r.d - 1) as in_cooldown
) cd
