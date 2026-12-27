{% macro insight_week_v1(today, observations) %}
with samples as (
    select day, case when sleep > 0 and sleep <= 24 then round(sleep*60)::int end as minutes,
           case when steps >= 0 then round(steps)::int end as steps,
           case when recovery between 0 and 100 then recovery end as recovery
    from jsonb_to_recordset({{ observations }}) as p(day date, sleep numeric, steps numeric, recovery int)
    where day between {{ today }} - 28 and {{ today }}
), reference as (
    select jsonb_strip_nulls(jsonb_build_object(
      'sleep_min', case when count(minutes) >= 10 then percentile_cont(0.5) within group (order by minutes) end,
      'recorded_steps', case when count(steps) >= 10 then percentile_cont(0.5) within group (order by steps) end,
      'morning_recovery', case when count(recovery) >= 10 then percentile_cont(0.5) within group (order by recovery) end
    )) as medians
    from samples where day < {{ today }}
), morning as (
    select max(recovery) filter (where day = {{ today }}) as current_score,
           max(recovery) filter (where day = {{ today }} - 1) as yesterday,
           max(recovery) filter (where day = {{ today }} - 2) as two_days_ago
    from samples
)
select to_char({{ today }} - ago,'YYYY-MM-DD'), minutes, steps, recovery, medians::text,
       case when ago = 0 and current_score is not null then
         jsonb_strip_nulls(jsonb_build_object(
           'vs_yesterday', sign(current_score - yesterday),
           'vs_prior_28_day_median', sign(current_score - (medians->>'morning_recovery')::numeric),
           'yesterday_vs_day_before', sign(yesterday - two_days_ago),
           'story', nullif(concat_ws(' ',
             case when (current_score-yesterday)*(yesterday-two_days_ago)>0 then
               concat('Morning recovery ', case when current_score>yesterday then 'rose' else 'fell' end,
                 ' yesterday and again today. Today the change was ',
                 case when abs(current_score-yesterday)<abs(yesterday-two_days_ago) then 'smaller than yesterday.'
                      when abs(current_score-yesterday)>abs(yesterday-two_days_ago) then 'larger than yesterday.'
                      else 'the same size as yesterday.' end)
             when current_score>yesterday then 'Morning recovery was higher than yesterday.'
             when current_score<yesterday then 'Morning recovery was lower than yesterday.'
             when current_score=yesterday then 'Morning recovery was unchanged since yesterday.' end,
             case sign(current_score-(medians->>'morning_recovery')::numeric)
               when 1 then 'Morning recovery was above the recent personal median.'
               when -1 then 'Morning recovery was below the recent personal median.' end
           ), '')
         ))::text
       end,
       case when ago between 1 and 5 then jsonb_strip_nulls(jsonb_build_object(
           'sleep_min', sign(minutes - lag(minutes) over w),
           'recorded_steps', sign(steps - lag(steps) over w),
           'morning_recovery', sign(recovery - lag(recovery) over w)
       ))::text end
from generate_series(6,0,-1) as g(ago)
left join samples on day = {{ today }} - ago
cross join reference cross join morning
window w as (order by ago desc)
order by ago desc
{% endmacro %}
