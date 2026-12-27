{% macro briefing_metric_trends() %}
with means as (
  select profile,capture,metric,max(value) filter(where ordinal=1) as current_value,
    avg(value order by ordinal) filter(where ordinal between 2 and 8) as baseline7,
    avg(value order by ordinal) filter(where ordinal>1) as baseline30,
    count(value) filter(where ordinal between 2 and 31) as spread_n,
    stddev_samp(value) filter(where ordinal between 2 and 31) as spread from series group by 1,2,3
), scaled as (
  select *,coalesce((current_value-baseline7)/nullif(baseline7,0)*100*10,0) as x7,
    coalesce((current_value-baseline30)/nullif(baseline30,0)*100*10,0) as x30,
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
select profile,capture,metric,current_value,baseline7,baseline30,pct7,pct30,
  -- Colour only a change larger than the person's own day-to-day spread (one SD of up to 30 previous days, at least
  -- 7 measured). Before, any change over 1 % was coloured, which is far inside ordinary noise (audit baselines F23).
  case when spread_n<7 or abs(pct7)<=1 or abs(current_value-baseline7)<=spread then 'neutral'
       when pct7*direction>0 then 'positive' when pct7*direction<0 then 'negative' else 'neutral' end as status7,
  case when spread_n<7 or abs(pct30)<=1 or abs(current_value-baseline30)<=spread then 'neutral'
       when pct30*direction>0 then 'positive' when pct30*direction<0 then 'negative' else 'neutral' end as status30
from changes
{% endmacro %}
