{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- insight_day receipts (formula versions 1 to 8) selected for this worker
-- pass, with the policy of this build. A receipt whose date is not a valid
-- date, or differs from the decision key, produces no result: the worker
-- blocks it as missing_stage. The usual wake time (wake_n) and the sleep need
-- (need_n) are fields of a /1 receipt; a /2 receipt carries their raw inputs
-- and dbt computes them here (insight_typical_wake_v1, insight_sleep_need_v1).
with base as (
    select j.decision_key, j.input_hash, j.formula_version, j.inputs, (j.inputs->>'date')::date as d, p.policy
    from {{ adapter.quote(target.schema) }}.hdbt_decision_inputs j
    join {{ adapter.quote(target.schema) }}.hdbt_i_decisions using (metric, decision_key, input_hash)
    cross join {{ ref('semantic_metric_presentation_v1') }} p
    where j.metric = 'insight_day' and j.formula_version in (1, 2, 3, 4, 5, 6, 7, 8)
    {%- if var('insight_only_version', none) %}
      -- a build of one decision model (the rule tests) takes only the receipts of its version
      and j.formula_version = {{ var('insight_only_version') | int }}
    {%- endif %}
      and jsonb_typeof(j.inputs) = 'object'
      and pg_input_is_valid(j.inputs->>'date', 'date')
      and j.decision_key = j.inputs->>'date'
    {%- if var('insight_policy_rev', none) %}
      -- the worker computes only receipts of the policy revision of its own image
      and j.inputs->>'policy_rev' = '{{ var("insight_policy_rev") }}'
    {%- endif %}
), v2 as (
    select * from base where formula_version >= 2
), need as (
    {{ insight_sleep_need_v1('v2') }}
), wake as (
    {{ insight_typical_wake_v1('v2') }}
)
select b.decision_key, b.input_hash, b.formula_version, b.inputs, b.d, b.policy,
       {{ insight_json_float("b.inputs->'readiness'") }} as readiness_n,
       case when b.formula_version >= 2 then w.wake_min::float8
            else {{ insight_json_float("b.inputs->'typical_wake_min'") }} end as wake_n,
       case when b.formula_version >= 2 then nd.need_h
            else {{ insight_json_float("b.inputs->'sleep_need_h'") }} end as need_n,
       nd.basis as need_basis, nd.n as need_n_nights, nd.window_from, nd.window_to
from base b
left join need nd using (input_hash)
left join wake w using (input_hash)
