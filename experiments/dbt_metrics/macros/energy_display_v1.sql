{% macro energy_display_v1(input) %}
with source as (
  select bank, drain_delta, stale from {{ input }}
), status as (
  select *, case when stale then 'stale' when bank is null then 'no_value' else 'ok' end as state
  from source
), shown as (
  select *,
    case when state='ok' then greatest(0, least(100, bank)) end as display,
    case when state='ok' then greatest(0, drain_delta) end as drain
  from status
), capacity as (
  select *, case when state='ok' then least(100, display + drain) end as capacity
  from shown
)
select state as status,
  display,
  drain,
  capacity,
  case when state='ok' and bank>=0 and drain_delta>=0 and bank+drain_delta<=100 then capacity end as morning_level,
  case when state<>'ok' then null
    when display>=70 then 'good'
    when display>=40 then 'medium'
    when display>=20 then 'low'
    else 'critical' end as band,
  case when state='ok' and capacity>0 then round(display::numeric*100/capacity)::int end as fill_pct
from capacity
{% endmacro %}
