{% macro grid_daily_baselines_v1(daily, hourly, dates) %}
-- Baselines of the unified grid, rule 1, stored per date so every composite
-- keeps its denominators. "Usual" steps and active energy of date D are taken
-- over the days D-28..D-1 with a positive total: the mean (the old load, f4,
-- reads it) and the median with the day count (load_v1 reads it; one late or
-- odd day barely moves a median). usual_pace[h] is the median, over those days
-- that have both channels, of the load a day had reached by the end of local
-- hour h, in load_v1 units against D's medians: where a usual day stands at
-- that hour.
with win as (
    select d.date, b.date as base_date, b.steps, b.active_kcal
    from {{ dates }} d
    join {{ daily }} b on b.date::date between d.date::date - 28 and d.date::date - 1
), usual as (
    select d.date,
           avg(w.steps) filter (where w.steps > 0) as usual_steps_mean,
           percentile_cont(0.5) within group (order by w.steps) filter (where w.steps > 0) as usual_steps_median,
           count(*) filter (where w.steps > 0) as steps_days,
           avg(w.active_kcal) filter (where w.active_kcal > 0) as usual_kcal_mean,
           percentile_cont(0.5) within group (order by w.active_kcal) filter (where w.active_kcal > 0) as usual_kcal_median,
           count(*) filter (where w.active_kcal > 0) as kcal_days
    from {{ dates }} d left join win w on w.date = d.date
    group by d.date
), base_hours as (
    select w.date, w.base_date, h.hour,
           (select coalesce(sum(m.steps),0) from {{ hourly }} m where m.date = w.base_date and m.local_hour <= h.hour) as steps_by,
           (select coalesce(sum(m.active_kcal),0) from {{ hourly }} m where m.date = w.base_date and m.local_hour <= h.hour) as kcal_by
    from win w cross join generate_series(0,23) as h(hour)
    where w.steps > 0 and w.active_kcal > 0
), pace as (
    select b.date, b.hour,
           percentile_cont(0.5) within group (order by
               100*(0.5*b.steps_by/u.usual_steps_median + 0.5*b.kcal_by/u.usual_kcal_median)) as pct
    from base_hours b join usual u using (date)
    where u.usual_steps_median > 1 and u.usual_kcal_median > 1
    group by b.date, b.hour
)
select u.date, u.usual_steps_mean, u.usual_steps_median, u.steps_days::smallint as steps_days,
       u.usual_kcal_mean, u.usual_kcal_median, u.kcal_days::smallint as kcal_days,
       (select jsonb_agg(round(p.pct::numeric,1) order by p.hour) from pace p where p.date = u.date) as usual_pace
from usual u
{% endmacro %}
