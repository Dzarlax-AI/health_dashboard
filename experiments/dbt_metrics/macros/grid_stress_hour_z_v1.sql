{% macro grid_stress_hour_z_v1(slots, baselines) %}
-- Unified grid rule 3 (day stress): z of every rest hour slot
-- (grid_rest_hour_v1) against its awake date's rest baseline
-- (grid_rest_baseline_v1): (estimate - center) / spread. NULL for a slot that
-- is not a rest hour or whose date has no baseline (cold).
select s.*, case when s.rest_hour then (s.hr_est - b.center) / b.spread end as z
from {{ slots }} s
left join {{ baselines }} b on b.date = s.date
{% endmacro %}
