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
-- Formula 7 drops the stress cap but keeps the sleep-debt cap. Stress takes precedence over sleep_debt in the
-- headline key, so a stress day with short sleep hands the score 'sleep_debt': otherwise removing the night of
-- D (stress gone, sleep_debt left) would add a cap that the full data did not have (rule 7).
select i.case_id,case when h.key='stress' and coalesce((h.steps#>>'{sleep_debt,fired}')::boolean,false) then 'sleep_debt'
                      else coalesce(h.key,'') end as headline
from {{ inputs }} i left join h on h.profile=i.case_id
{% endmacro %}
