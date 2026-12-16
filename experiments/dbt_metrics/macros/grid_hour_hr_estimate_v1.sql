{% macro grid_hour_hr_estimate_v1(hr_points, windows, tz) %}
-- Unified grid rule 3 (day stress): the heart-rate estimate of every hour of
-- every awake window, as Go HourlyHRSeriesForAwakeWindow (hourly_hr_series.go)
-- computes it: a minute cell is the median of the minute's samples, a
-- 5-minute bucket the median of its minute cells, the hour the median of its
-- buckets. buckets is the number of covered 5-minute buckets; coverage_ok from
-- 3 (MinBucketsPerHour). Hours are whole UTC hours, as in Go.
-- Samples are cut to the exact window [awake_start, awake_end) of their date by
-- instant. Go compares the date strings instead; the two differ only on
-- archived XML rows whose stored offset is not the profile's (a boundary hour
-- can then take or lose such a row).
--   hr_points: heart_rate metric_points (date, qty, quality), read at least
--              one day wider than the windows on each side;
--   windows:   (date, awake_start, awake_end), one row per awake date;
--   tz:        SQL text expression naming the profile zone.
with samples as (
    select w.date, s.ts, s.qty
    from (select p.date::timestamptz as ts, p.qty::float8 as qty
          from {{ hr_points }} p
          where p.quality = 'ok' and pg_input_is_valid(p.date, 'timestamp with time zone')) s
    -- A window ends on the day after its date at the latest, so a sample can
    -- only belong to the window of its local date or of the day before.
    cross join lateral (values ((s.ts at time zone {{ tz }})::date),
                               ((s.ts at time zone {{ tz }})::date - 1)) c(d)
    join {{ windows }} w on w.date::date = c.d
    where s.ts >= w.awake_start and s.ts < w.awake_end
), minute_cells as (
    select date, date_trunc('minute', ts, 'UTC') as minute,
           percentile_cont(0.5) within group (order by qty) as minute_value,
           count(*) as minute_samples
    from samples
    group by 1, 2
), five_min as (
    select date, date_trunc('hour', minute, 'UTC') as hour_start,
           floor(extract(minute from minute at time zone 'UTC') / 5) as bucket5,
           percentile_cont(0.5) within group (order by minute_value) as bucket_value,
           sum(minute_samples) as bucket_samples
    from minute_cells
    group by 1, 2, 3
)
select date, hour_start,
       percentile_cont(0.5) within group (order by bucket_value) as hr_est,
       count(*)::int as buckets,
       sum(bucket_samples)::int as samples,
       count(*) >= 3 as coverage_ok
from five_min
group by date, hour_start
{% endmacro %}
