{% macro readiness_headline_v4(inputs) %}
/*
  Headline key of a readiness v4 receipt. `inputs` columns: case_id text and the raw headline
  inputs of the receipt (headline_inputs): h_rhr, h_hrv, h_sleep float8[] (calendar-aligned,
  newest first, NULL = no data) and h_awake float8. Output: one row per input, case_id and
  headline ('' = no headline, or no headline inputs in the receipt: a history receipt).
  headline_v1 is the same macro the live briefing runs, so the cap the worker applies equals
  the cap the Go evaluation applies.
*/
with h_in as (
    select case_id as profile,0 as capture,h_rhr as rhr,h_hrv as hrv,h_sleep as sleep,h_awake as awake
    from {{ inputs }} where h_rhr is not null or h_hrv is not null or h_sleep is not null
), h as (
    {{ headline_v1('h_in') }}
)
select i.case_id,coalesce(h.key,'') as headline
from {{ inputs }} i left join h on h.profile=i.case_id
{% endmacro %}
