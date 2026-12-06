{{ config(enabled=var('hdbt_decision_worker', false), materialized='ephemeral') }}

-- dbt reads the insight policy from this model's native properties at compile
-- time (models/metric_presentation.yml). The reader-facing texts stay in Go.
select '{{ tojson(model.config.meta["health_presentation"]["insight_policy"] if execute else {}) | replace("'", "''") }}'::jsonb as policy
