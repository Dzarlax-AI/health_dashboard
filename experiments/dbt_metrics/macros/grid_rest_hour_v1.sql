{% macro grid_rest_hour_v1(estimates, windows, step_hours, workouts, tz) %}
-- Unified grid rule 3 (day stress): every hour slot of every awake window and
-- whether it is a rest hour. Slots are the whole UTC hours from the hour of
-- awake_start to awake_end (Go emitHourSlots). A rest hour:
--   * has a covered heart-rate estimate (grid_hour_hr_estimate_v1, >= 3 buckets);
--   * overlaps no workout including 30 minutes after it: the instant interval
--     [start, end + 30 min) and the slot [hour_start, hour_end) do not overlap
--     (flag stress_workout);
--   * has fewer than 1000 physical steps in its wall hour (flag stress_movement).
--     A wall hour without a step row has 0 steps, but only if the awake date
--     has at least one step row; otherwise no hour of the window is a rest hour
--     (flag stress_missing_steps): unknown movement is not stillness. Hours of
--     the window after midnight are judged by the awake date's step rows too.
-- Steps come from the physical step hours (one source per physical hour), the
-- same rows the grid's measured layer and the daily totals add up.
--   estimates:  grid_hour_hr_estimate_v1 rows;
--   windows:    (date, awake_start, awake_end);
--   step_hours: physical step hours (hour 'YYYY-MM-DD HH..', avg_val);
--   workouts:   (start_time, end_time) timestamptz;
--   tz:         SQL text expression naming the profile zone.
with slots as (
    select w.date, g as hour_start, g + interval '1 hour' as hour_end, w.awake_start, w.awake_end
    from {{ windows }} w
    cross join lateral generate_series(date_trunc('hour', w.awake_start, 'UTC'), w.awake_end, interval '1 hour') g
    where g < w.awake_end
), steps as (
    select substring(hour,1,10) as date, substring(hour,12,2)::int as local_hour,
           sum(avg_val::float8) as steps
    from {{ step_hours }}
    group by 1, 2
), step_days as (
    select distinct date from steps
), keyed as (
    select s.*, to_char(s.hour_start at time zone {{ tz }}, 'YYYY-MM-DD') as wall_date,
           extract(hour from s.hour_start at time zone {{ tz }})::int as wall_hour
    from slots s
), judged as (
    select k.*, e.hr_est, coalesce(e.buckets, 0) as buckets,
           coalesce(e.coverage_ok, false) and e.hr_est > 0 as covered,
           case when sd.date is not null then coalesce(st.steps, 0) end as steps,
           sd.date is null as missing_steps,
           exists (select 1 from {{ workouts }} x
                    where x.start_time < k.hour_end
                      and x.end_time + interval '30 minutes' > k.hour_start) as workout
    from keyed k
    left join {{ estimates }} e on e.date = k.date and e.hour_start = k.hour_start
    left join steps st on st.date = k.wall_date and st.local_hour = k.wall_hour
    left join step_days sd on sd.date = k.date
)
select date, hour_start, hour_end, awake_start, awake_end, wall_date, wall_hour,
       hr_est, buckets, covered, steps,
       covered and not workout and not missing_steps and steps < 1000 as rest_hour,
       array_remove(array[
           case when workout then 'stress_workout' end,
           case when steps >= 1000 then 'stress_movement' end,
           case when missing_steps then 'stress_missing_steps' end], null) as flags
from judged
{% endmacro %}
