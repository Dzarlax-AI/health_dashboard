{% macro energy_bank_drain_v1(active_kcal, hr_load, alpha_factor, beta, stress_enabled) %}
-- The day drain of energy_bank_v3 (terms/raw CTEs) for one set of inputs, so the
-- unified grid can apply it to the inputs as of the end of an hour. NULL when the
-- active kcal is unknown (the activity gate covers BOTH terms). Keep in lockstep
-- with energy_bank_v3; TestGridEnergyMatchesSolver compares them on every day.
case when ({{ active_kcal }}) >= 0 then
    case when ({{ active_kcal }}) > 0 and ({{ active_kcal }}) < 'Infinity'::float8
              and ({{ alpha_factor }}) > 0 and ({{ alpha_factor }}) < 'Infinity'::float8
         then ({{ active_kcal }})*({{ alpha_factor }}) else 0.0 end
  + case when ({{ stress_enabled }}) and ({{ beta }}) > 0 and ({{ beta }}) < 'Infinity'::float8
              and ({{ hr_load }}) > 0 and ({{ hr_load }}) < 'Infinity'::float8
         then ({{ hr_load }})*({{ beta }}) else 0.0 end
end
{% endmacro %}
