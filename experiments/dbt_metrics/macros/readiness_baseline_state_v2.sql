{% macro readiness_baseline_state_v2(baselines) %}
-- State of the baseline of each readiness component of formula 5, counted by calendar window
-- (the baseline nights dated D-29..D-7 of the component's cohort), never as total - 7.
-- baselines holds one row per component: pos, key, baseline_n (observations in the baseline
-- window), min_n (the component's minimum: 7 nights for the night heart rate and HRV, 2 for the
-- positional sleep series) and spread (the baseline spread, null when unknown).
-- baseline_n < min_n: insufficient_observations; a spread under 1e-9: zero_spread; else valid.
-- n is always baseline_n. One row: baselines, a JSON array of {key, state, n} in pos order.
select coalesce(jsonb_agg(jsonb_build_object('key',b.key,'state',b.state,'n',b.n) order by b.pos),'[]'::jsonb)::text as baselines
from (
    select x.pos, x.key,
           case when coalesce(x.baseline_n,0) < x.min_n then 'insufficient_observations'
                when x.spread is not null and x.spread < 1e-9::float8 then 'zero_spread'
                else 'valid' end as state,
           coalesce(x.baseline_n,0) as n
    from {{ baselines }} x
) b
{% endmacro %}
