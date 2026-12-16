{% macro grid_stress_p90_v1(days, dates) %}
-- Unified grid rule 3 (day stress): the 90th percentile (linear, as
-- percentile_cont) of the completed day-stress index of D-60..D-1 for every
-- date D in dates, and how many days it read. Only days measured against a
-- full baseline count. The badge reads it only from 20 days.
--   days:  (date, day_stress, kind, complete) final day cuts (grid_day_stress_v1);
--   dates: (date).
select d.date, percentile_cont(0.9) within group (order by h.day_stress) as p90,
       count(h.day_stress) as days
from {{ dates }} d
left join {{ days }} h on h.date::date between d.date::date - 60 and d.date::date - 1
     and h.kind = 'full' and h.complete and h.day_stress is not null
group by d.date
{% endmacro %}
