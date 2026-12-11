{% macro readiness_headline_v6(inputs) %}
/*
  Headline key of a readiness formula 7 receipt: readiness_headline_v5 over headline_v3 (freshness and the
  night heart-rate spread floor) instead of headline_v2. Otherwise as readiness_headline_v5:
  Headline key of a readiness formula 5 receipt. `inputs` columns: case_id text, target_date (date or text),
  night_hr and night_hrv (jsonb night arrays of the receipt), h_sleep float8[] (calendar-aligned, newest
  first, NULL = no data) and h_awake float8. Output: one row per input, case_id and headline ('' = no
  headline, or no headline inputs in the receipt: a history receipt). headline_v3 is the macro the live
  briefing runs, so the cap the worker applies equals the cap the Go evaluation applies.
*/
with h_in as (
    select case_id as profile,0 as capture,target_date,night_hr,night_hrv,h_sleep as sleep,h_awake as awake
    from {{ inputs }} where h_sleep is not null
), h as (
    {{ headline_v3('h_in') }}
)
select i.case_id,coalesce(h.key,'') as headline
from {{ inputs }} i left join h on h.profile=i.case_id
{% endmacro %}
