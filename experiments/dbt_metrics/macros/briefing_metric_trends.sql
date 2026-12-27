{% macro briefing_metric_trends() %}
-- pct7: today against the mean of the last week. pct30: today against the usual value, the one every other
-- reader shows: usual_hours of grid_sleep_days for sleep (the usual column of series), the median of the 28
-- days before, at least 10 of them, for the rest. Without a usual value there is no pct30.
with means as (
  select profile,capture,metric,max(value) filter(where ordinal=1) as current_value,
    avg(value order by ordinal) filter(where ordinal between 2 and 8) as baseline7,
    case when metric in ('sleep_total','night_sleep_total') then max(usual)
         when count(value) filter(where ordinal between 2 and 29 and value>0)>=10
         then percentile_cont(0.5) within group (order by value) filter(where ordinal between 2 and 29 and value>0) end as usual,
    count(value) filter(where ordinal between 2 and 29) as spread_n,
    stddev_samp(value) filter(where ordinal between 2 and 29) as spread from series group by 1,2,3
), scaled as (
  select *,coalesce((current_value-baseline7)/nullif(baseline7,0)*100*10,0) as x7,
    coalesce((current_value-usual)/nullif(usual,0)*100*10,0) as x30,
    -- direction = the catalog good_direction of the card metric (metric_presentation.yml): higher_better 1,
    -- lower_better -1, target band or neutral 0 (status always neutral: a rise is not better or worse).
    -- Science audit stage 7 (baselines F26): before, every metric but resting heart rate counted a rise as positive.
    -- TestBriefingTrendDirectionsFollowCatalog keeps this list equal to the catalog.
    case metric when 'step_count' then 1 when 'heart_rate_variability' then 1 when 'resting_heart_rate' then -1
         else 0 end as direction from means
), changes as (
  select *, sign(x7)*(floor(abs(x7))+(abs(x7)-floor(abs(x7))>=0.5)::int)/10 as pct7,
    sign(x30)*(floor(abs(x30))+(abs(x30)-floor(abs(x30))>=0.5)::int)/10 as pct30
  from scaled
)
select profile,capture,metric,current_value,baseline7,usual,pct7,pct30,
  -- Colour only a change larger than the person's own day-to-day spread (one SD of the 28 previous days, at least
  -- 7 measured). Before, any change over 1 % was coloured, which is far inside ordinary noise (audit baselines F23).
  case when spread_n<7 or abs(pct7)<=1 or abs(current_value-baseline7)<=spread then 'neutral'
       when pct7*direction>0 then 'positive' when pct7*direction<0 then 'negative' else 'neutral' end as status7,
  case when spread_n<7 or abs(pct30)<=1 or abs(current_value-usual)<=spread then 'neutral'
       when pct30*direction>0 then 'positive' when pct30*direction<0 then 'negative' else 'neutral' end as status30
from changes
{% endmacro %}
