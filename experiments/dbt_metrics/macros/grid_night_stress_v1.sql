{% macro grid_night_stress_v1(daily) %}
-- Night autonomic stress of the unified grid, rule 1: the formula 4 stress of the
-- Energy fallback (energy_legacy_v1_f3: 100 x min(1, (max(0, rhr_z) + max(0, -hrv_z)) / 2))
-- on the grid's night z of the wake date (grid_night_z_v1, the z the legacy
-- inputs read). An absent channel drops its term; a date without either z has no
-- night stress (NULL, never 0).
select date, night_hrv_z, night_rhr_z,
       case when night_hrv_z is null and night_rhr_z is null then null
            else floor(0.5 + 100 * least(1, (greatest(0, coalesce(night_rhr_z, 0)) + greatest(0, -coalesce(night_hrv_z, 0))) / 2))::int
       end as night_stress
from {{ daily }}
{% endmacro %}
