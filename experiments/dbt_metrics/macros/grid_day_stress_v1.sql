{% macro grid_day_stress_v1(slots, windows, baselines, p90, cuts) %}
-- Unified grid rule 3 (day stress): the day-stress index of an awake date as
-- of an instant (a cut). z of a rest hour = (estimate - center) / spread of the
-- date's rest baseline (grid_rest_baseline_v1).
--   * day_stress (index A) = 100 x the share of the date's rest hours with
--     z > 1 that are complete at the cut: a slot counts once it has ended, or
--     once the awake window has ended (no later sample can change it).
--   * Fewer than 4 such rest hours: NULL, flag stress_data_accruing before the
--     awake window ends, else stress_insufficient_rest_hours. No baseline: NULL,
--     flag stress_cold_baseline. Never 0 for missing data.
--   * A final (daily) cut is NULL with stress_data_accruing until the awake
--     window has ended.
--   * stress_elevated (full baseline, an index exists): at least 2 rest hours
--     with z > 2; or, once the window has ended, the index above the 90th
--     percentile of the date's own previous 60 calendar days (p90, at least 20
--     days with a value) and above 0. A preliminary baseline never raises it.
--   slots:     grid_rest_hour_v1 rows with z (grid_stress_hour_z_v1);
--   windows:   (date, awake_start, awake_end);
--   baselines: grid_rest_baseline_v1 rows (date, kind, center, spread, ...);
--   p90:       (date, p90, days);
--   cuts:      (date, cut_key, t, final).
with counted as (
    select c.date, c.cut_key, c.t, c.final, w.awake_end,
           count(*) filter (where r.rest_hour) as rest_n,
           count(*) filter (where r.z > 1) as over1,
           count(*) filter (where r.z > 2) as over2
    from {{ cuts }} c
    join {{ windows }} w on w.date = c.date
    left join {{ slots }} r on r.date = c.date and r.hour_start < c.t
         and (r.hour_end <= c.t or w.awake_end <= c.t)
    group by c.date, c.cut_key, c.t, c.final, w.awake_end
), scored as (
    select k.*, b.kind, w_done.complete,
           case when b.kind is not null and k.rest_n >= 4 then 100.0 * k.over1 / k.rest_n end as idx,
           p.p90, coalesce(p.days, 0) as p90_days
    from counted k
    cross join lateral (select k.awake_end <= k.t as complete) w_done
    left join {{ baselines }} b on b.date = k.date
    left join {{ p90 }} p on p.date = k.date
), judged as (
    select s.*,
           coalesce(s.kind = 'full' and s.idx is not null
               and (s.over2 >= 2 or (s.complete and s.p90_days >= 20 and s.idx > 0 and s.idx > s.p90)), false) as elevated,
           case when s.final and not s.complete then null else s.idx end as day_stress
    from scored s
)
select date, cut_key, t, final, complete, kind, rest_n, over1, over2, day_stress, elevated,
       array_remove(array[
           case when kind is null then 'stress_cold_baseline' end,
           case when kind = 'preliminary' then 'stress_preliminary_baseline' end,
           case when kind is not null and day_stress is null then
                case when not complete then 'stress_data_accruing' else 'stress_insufficient_rest_hours' end end,
           case when elevated then 'stress_elevated' end], null) as flags
from judged
{% endmacro %}
