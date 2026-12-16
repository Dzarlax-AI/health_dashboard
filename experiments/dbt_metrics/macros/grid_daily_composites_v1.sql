{% macro grid_daily_composites_v1(dates, load, night) %}
-- Daily composites of the unified grid, rule 1: the load at the end of the
-- last measured hour of the day (load_v1, f4) and the night vitals of the wake
-- date (grid_night_z_v1). Flags explain every absent value: thin_baseline and
-- missing_channel (load), hrv_/rhr_ + cohort_warming or stale (night), and
-- hrv_capped when a limited HRV night was held at z = -0.75.
with eod as (
    select distinct on (date) date, load_pct, load_f4, load_version, flags
    from {{ load }} order by date, local_hour desc
)
select d.date, e.load_pct, e.load_f4, e.load_version,
       n.hrv as night_hrv, n.rhr as night_rhr, n.hrv_z::real as night_hrv_z, n.rhr_z::real as night_rhr_z,
       n.hrv_quality as night_hrv_quality, coalesce(n.hrv_capped,false) as night_hrv_capped,
       n.rule_version as night_version,
       coalesce(e.flags,'{}') || array_remove(array[
           case when n.hrv_reason is not null then 'hrv_'||n.hrv_reason end,
           case when n.rhr_reason is not null then 'rhr_'||n.rhr_reason end,
           case when n.hrv_capped then 'hrv_capped' end], null) as flags
from {{ dates }} d
left join eod e using (date)
left join {{ night }} n using (date)
where e.date is not null or n.date is not null
{% endmacro %}
