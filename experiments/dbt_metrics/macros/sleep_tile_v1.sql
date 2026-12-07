{% macro sleep_tile_v1(inputs) %}
{# Dashboard sleep tile. Inputs (one row): score_pct (numeric, NULL when unscored), confidence (text),
   score_date (text), night_hours (float8, latest recorded night, NULL when none), night_date (text).
   mode 'score' when a score exists and its confidence is not 'provisional'; otherwise 'duration' with the
   latest night's hours and its own date (never an average); otherwise 'none'. A night of 0 hours is no night. #}
select case when i.score_pct is not null and coalesce(i.confidence,'')<>'provisional' then 'score'
            when i.night_hours is not null and i.night_hours>0 then 'duration'
            else 'none' end as mode,
       case when i.score_pct is not null and coalesce(i.confidence,'')<>'provisional' then i.score_pct::float8
            when i.night_hours is not null and i.night_hours>0 then i.night_hours end as value,
       case when i.score_pct is not null and coalesce(i.confidence,'')<>'provisional' then i.score_date
            when i.night_hours is not null and i.night_hours>0 then i.night_date end as date
from {{ inputs }} i
limit 1
{% endmacro %}
