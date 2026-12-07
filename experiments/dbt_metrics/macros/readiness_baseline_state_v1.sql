{% macro readiness_baseline_state_v1(baselines) %}
-- State of the days 8..30 baseline of each readiness component. baselines holds
-- one row per component: pos, key, total (observations of the component, the
-- 7 recent days included) and spread (the baseline spread, null when unknown).
-- Fewer than 9 observations: insufficient_observations, n = total. Otherwise n is the
-- count without the 7 recent days; a spread under 1e-9 is zero_spread, else valid.
-- One row: baselines, a JSON array of {key, state, n} in pos order.
select coalesce(jsonb_agg(jsonb_build_object('key',b.key,'state',b.state,'n',b.n) order by b.pos),'[]'::jsonb)::text as baselines
from (
    select x.pos, x.key,
           case when x.total < 9 then 'insufficient_observations'
                when x.spread is not null and x.spread < 1e-9::float8 then 'zero_spread'
                else 'valid' end as state,
           case when x.total < 9 then x.total else x.total - 7 end as n
    from {{ baselines }} x
) b
{% endmacro %}
