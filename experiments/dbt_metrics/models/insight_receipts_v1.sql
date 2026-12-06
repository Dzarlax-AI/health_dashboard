{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- insight_day/1 receipts selected for this worker pass, with the policy of this
-- build. A receipt whose date is not a valid date, or differs from the decision
-- key, produces no result: the worker blocks it as missing_stage.
select j.decision_key, j.input_hash, j.inputs, (j.inputs->>'date')::date as d, p.policy,
       {{ insight_json_float("j.inputs->'readiness'") }} as readiness_n,
       {{ insight_json_float("j.inputs->'typical_wake_min'") }} as wake_n,
       {{ insight_json_float("j.inputs->'sleep_need_h'") }} as need_n
from {{ adapter.quote(target.schema) }}.hdbt_decision_inputs j
join {{ adapter.quote(target.schema) }}.hdbt_i_decisions using (metric, decision_key, input_hash)
cross join {{ ref('semantic_metric_presentation_v1') }} p
where j.metric = 'insight_day' and j.formula_version = 1
  and jsonb_typeof(j.inputs) = 'object'
  and pg_input_is_valid(j.inputs->>'date', 'date')
  and j.decision_key = j.inputs->>'date'
{%- if var('insight_policy_rev', none) %}
  -- the worker computes only receipts of the policy revision of its own image
  and j.inputs->>'policy_rev' = '{{ var("insight_policy_rev") }}'
{%- endif %}
