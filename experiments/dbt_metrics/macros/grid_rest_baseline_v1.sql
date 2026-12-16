{% macro grid_rest_baseline_v1(rest, dates) %}
-- Unified grid rule 3 (day stress): the personal resting heart rate by day of
-- every date D in dates, from rest hours (grid_rest_hour_v1) of earlier days.
--   * A base day is a day with at least 3 rest hours; its value is the median
--     of its rest-hour estimates.
--   * full: the base days of D-29..D-7 (the week before D is left out, as for
--     the night baselines, so a few days of illness do not move the norm at
--     once), at least 7 of them.
--   * preliminary (a new profile): no full baseline, but at least 3 base days
--     in D-29..D-1. Readers mark it "preliminary"; it never raises the badge.
--   * center: the median of the base-day medians (every day weighs the same).
--   * spread: 1.4826 x the weighted median of |hour - center| over every rest
--     hour of the base days, a hour weighing 1 / (rest hours of its day), so
--     every day weighs the same and the spread holds the day-to-day swing
--     too. Floor 3 bpm.
-- No row: cold baseline.
--   rest:  (date, hr_est) of completed rest hours;
--   dates: (date) the dates to evaluate.
with day_rest as (
    select date, count(*) as n, percentile_cont(0.5) within group (order by hr_est) as med
    from {{ rest }}
    group by date
    having count(*) >= 3
), candidates as (
    select d.date, r.date as base_date, r.n, r.med,
           r.date::date <= d.date::date - 7 as in_full
    from {{ dates }} d
    join day_rest r on r.date::date between d.date::date - 29 and d.date::date - 1
), kinds as (
    select date,
           case when count(*) filter (where in_full) >= 7 then 'full'
                when count(*) >= 3 then 'preliminary' end as kind
    from candidates
    group by date
), chosen as (
    select c.*, k.kind
    from candidates c join kinds k using (date)
    where k.kind = 'full' and c.in_full or k.kind = 'preliminary'
), centers as (
    select date, kind, percentile_cont(0.5) within group (order by med) as center,
           count(*) as days, sum(n) as hours
    from chosen
    group by date, kind
), devs as (
    select c.date, abs(r.hr_est - c.center) as dev, 1.0::float8 / ch.n as w
    from centers c
    join chosen ch on ch.date = c.date
    join {{ rest }} r on r.date = ch.base_date
), cum as (
    select date, dev,
           sum(w) over (partition by date order by dev rows between unbounded preceding and current row) as acc
    from devs
), weighted as (
    select date, dev, acc, max(acc) over (partition by date) as total from cum
), wmed as (
    select distinct on (date) date, dev
    from weighted
    where acc >= total / 2
    order by date, acc, dev
)
select c.date, c.kind, c.center, greatest(3.0, 1.4826 * m.dev) as spread,
       c.days::smallint as days, c.hours::smallint as hours
from centers c join wmed m using (date)
{% endmacro %}
