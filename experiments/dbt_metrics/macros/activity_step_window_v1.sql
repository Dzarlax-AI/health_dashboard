{% macro activity_step_window_v1(hours, today) %}
{# Use the last observed local hour, including a measured zero. Input is the
   source-resolved step chart. A day without an observation through that hour
   is missing. Never replace a missing today with a partial earlier day. #}
with cutoff as (
  select max(substring(h.hour,12,2)) as hh
  from {{ hours }} h where left(h.hour,10) = {{ today }}
)
select left(h.hour,10) as date, sum(h.qty order by h.hour) as qty
from {{ hours }} h cross join cutoff c
where left(h.hour,10) <= {{ today }} and substring(h.hour,12,2) <= c.hh
group by left(h.hour,10)
{% endmacro %}
