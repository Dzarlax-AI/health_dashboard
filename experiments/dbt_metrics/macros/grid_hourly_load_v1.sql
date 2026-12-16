{% macro grid_hourly_load_v1(hourly, baselines) %}
-- Activity load of the unified grid, rule 1 (load_v1), at the end of every
-- measured hour: steps and active energy so far today against the usual day.
--   load_pct = 100 * (0.5 * steps_so_far / usual_steps_median
--                   + 0.5 * kcal_so_far  / usual_kcal_median), not capped:
--              150 means one and a half usual days.
--   load_f4  = the old strain (energy_legacy_v1): the same sum against the
--              28-day means, clamped to 0..100. Kept to compare with history.
--   usual_pace_pct = where a usual day stands by the end of this hour.
-- No load_pct (flag thin_baseline) when either usual has fewer than 7 days;
-- none (flag missing_channel) while a channel has no data yet today.
with cum as (
    select h.date, h.local_hour, h.hour_utc,
           sum(h.steps) over w as steps_so_far,
           sum(h.active_kcal) over w as kcal_so_far
    from {{ hourly }} h
    window w as (partition by h.date order by h.local_hour rows between unbounded preceding and current row)
)
select c.date, c.local_hour, c.hour_utc, c.steps_so_far::real as steps_so_far, c.kcal_so_far::real as kcal_so_far,
       case when b.steps_days >= 7 and b.kcal_days >= 7 and b.usual_steps_median > 1 and b.usual_kcal_median > 1
             and c.steps_so_far is not null and c.kcal_so_far is not null
            then (100*(0.5*c.steps_so_far/b.usual_steps_median + 0.5*c.kcal_so_far/b.usual_kcal_median))::real end as load_pct,
       floor(0.5+100*least(1,greatest(0,
           0.5*case when b.usual_steps_mean>1 then coalesce(c.steps_so_far,0)/b.usual_steps_mean else 0 end+
           0.5*case when b.usual_kcal_mean>1 then coalesce(c.kcal_so_far,0)/b.usual_kcal_mean else 0 end)))::smallint as load_f4,
       (b.usual_pace->>c.local_hour)::real as usual_pace_pct,
       1 as load_version,
       array_remove(array[
           case when coalesce(b.steps_days,0) < 7 or coalesce(b.kcal_days,0) < 7 then 'thin_baseline' end,
           case when c.steps_so_far is null or c.kcal_so_far is null then 'missing_channel' end], null) as flags
from cum c left join {{ baselines }} b using (date)
{% endmacro %}
