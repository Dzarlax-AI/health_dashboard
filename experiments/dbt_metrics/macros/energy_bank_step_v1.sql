{% macro energy_bank_step_v1(incoming, quality, drain) %}
-- One day step of energy_bank_v3 (steps CTE), formula revision 6 and later: the
-- morning capacity incoming + (100 - incoming) * quality, minus the drain, clamped
-- to [-50, 100]. A night without usable sleep input (quality NULL) holds the bank:
-- no restore and no drain. An unknown drain is 0 (activity_pending), never imputed.
-- Keep in lockstep with energy_bank_v3.
case when ({{ quality }}) is null then ({{ incoming }})
     else greatest(-50.0, least(100.0,
          ({{ incoming }}) + (100.0 - ({{ incoming }})) * ({{ quality }}) - coalesce(({{ drain }}), 0.0))) end
{% endmacro %}
