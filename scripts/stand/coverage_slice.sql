-- Coverage slice: how evenly each profile records and syncs data, last 90 days.
-- READ-ONLY. Emits aggregate counts only: no qty values, no payloads, no source names.
--
-- Run (lead, on production; see scripts/stand/README.md):
--   PGOPTIONS="-c default_transaction_read_only=on" psql "$DSN" -X -v ON_ERROR_STOP=1 -f scripts/stand/coverage_slice.sql
--
-- Mechanics: the first statement builds, from health_registry.users, one UNION ALL of
-- per-tenant SELECTs over <schema>.metric_points, then \gexec runs the generated analysis
-- statement. Nothing is created; no temp tables.

\set ON_ERROR_STOP on
\pset pager off

WITH reg AS (
    SELECT 'p' || row_number() OVER (ORDER BY schema_name) AS profile, schema_name
    FROM health_registry.users
    WHERE provisioning_state = 'active' AND schema_name IS NOT NULL
)
SELECT format($gen$
WITH profiles(profile, schema_name) AS (VALUES %1$s),
raw AS (%2$s),
pts AS (
    SELECT r.profile, r.schema_name, r.metric_name, r.source, r.origin, r.qty, r.received_at,
           CASE WHEN pg_input_is_valid(left(r.date, 10), 'date') THEN left(r.date, 10)::date END AS local_day,
           CASE WHEN r.date ~ '(Z|[+-][0-9]{2}:?[0-9]{2})$' AND pg_input_is_valid(r.date, 'timestamptz')
                THEN r.date::timestamptz END AS ts
    FROM raw r
),
pts_win AS (
    SELECT * FROM pts WHERE local_day BETWEEN current_date - 89 AND current_date
),
live_nights AS (
    SELECT DISTINCT profile, local_day FROM pts_win WHERE metric_name = 'sleep_total' AND qty > 0
),
hr_days AS (
    SELECT DISTINCT profile, local_day FROM pts_win WHERE metric_name = 'heart_rate'
),
wk_bounds AS (
    SELECT (date_trunc('week', (current_date - 89)::timestamp)::date
            + CASE WHEN date_trunc('week', (current_date - 89)::timestamp)::date < current_date - 89 THEN 7 ELSE 0 END) AS first_wk,
           date_trunc('week', current_date::timestamp)::date - 7 AS last_wk
),
weeks AS (
    SELECT p.profile, g.ws::date AS week_start
    FROM profiles p
    CROSS JOIN wk_bounds b
    CROSS JOIN generate_series(b.first_wk::timestamp, b.last_wk::timestamp, interval '7 days') AS g(ws)
),
night_weekly AS (
    SELECT w.profile, w.week_start, count(n.local_day) AS nights
    FROM weeks w
    LEFT JOIN live_nights n ON n.profile = w.profile
         AND n.local_day >= w.week_start AND n.local_day < w.week_start + 7
    GROUP BY w.profile, w.week_start
),
hr_weekly AS (
    SELECT w.profile, w.week_start, count(d.local_day) AS days
    FROM weeks w
    LEFT JOIN hr_days d ON d.profile = w.profile
         AND d.local_day >= w.week_start AND d.local_day < w.week_start + 7
    GROUP BY w.profile, w.week_start
),
night_gaps AS (
    SELECT profile, local_day - lag(local_day) OVER (PARTITION BY profile ORDER BY local_day) AS gap_days
    FROM live_nights
),
day_delay AS (
    -- Night sync delay: first arrival of the night's sleep data minus the
    -- latest sleep timestamp of that night (≈ wake). This is what decides
    -- whether the morning report has the night.
    SELECT profile, local_day, min(received_at) - max(ts) AS delay
    FROM pts_win
    WHERE origin = 'live' AND metric_name = 'sleep_total' AND qty > 0
      AND ts IS NOT NULL AND received_at IS NOT NULL
    GROUP BY profile, local_day
),
nsum AS (
    SELECT profile, count(*) AS weeks,
           count(*) FILTER (WHERE nights >= 5) AS b_5p,
           count(*) FILTER (WHERE nights BETWEEN 3 AND 4) AS b_3_4,
           count(*) FILTER (WHERE nights BETWEEN 1 AND 2) AS b_1_2,
           count(*) FILTER (WHERE nights = 0) AS b_0,
           min(nights) AS mn,
           percentile_cont(0.5) WITHIN GROUP (ORDER BY nights) AS med,
           max(nights) AS mx,
           sum(nights) AS total_nights
    FROM night_weekly GROUP BY profile
),
hsum AS (
    SELECT profile, count(*) AS weeks,
           count(*) FILTER (WHERE days >= 5) AS b_5p,
           count(*) FILTER (WHERE days BETWEEN 3 AND 4) AS b_3_4,
           count(*) FILTER (WHERE days BETWEEN 1 AND 2) AS b_1_2,
           count(*) FILTER (WHERE days = 0) AS b_0,
           min(days) AS mn,
           percentile_cont(0.5) WITHIN GROUP (ORDER BY days) AS med,
           max(days) AS mx,
           sum(days) AS total_days
    FROM hr_weekly GROUP BY profile
),
gsum AS (
    SELECT p.profile,
           coalesce(g.total, 0) AS total,
           coalesce(g.g_2, 0) AS g_2,
           coalesce(g.g_3_6, 0) AS g_3_6,
           coalesce(g.g_7_13, 0) AS g_7_13,
           coalesce(g.g_14p, 0) AS g_14p
    FROM profiles p
    LEFT JOIN (
        SELECT profile, count(*) FILTER (WHERE gap_days >= 2) AS total,
               count(*) FILTER (WHERE gap_days = 2) AS g_2,
               count(*) FILTER (WHERE gap_days BETWEEN 3 AND 6) AS g_3_6,
               count(*) FILTER (WHERE gap_days BETWEEN 7 AND 13) AS g_7_13,
               count(*) FILTER (WHERE gap_days >= 14) AS g_14p
        FROM night_gaps GROUP BY profile
    ) g ON g.profile = p.profile
),
dsum AS (
    SELECT p.profile,
           coalesce(d.total, 0) AS total,
           coalesce(d.d_lt6h, 0) AS d_lt6h,
           coalesce(d.d_6_24h, 0) AS d_6_24h,
           coalesce(d.d_1_3d, 0) AS d_1_3d,
           coalesce(d.d_gt3d, 0) AS d_gt3d
    FROM profiles p
    LEFT JOIN (
        SELECT profile, count(*) AS total,
               count(*) FILTER (WHERE delay < interval '6 hours') AS d_lt6h,
               count(*) FILTER (WHERE delay >= interval '6 hours' AND delay < interval '24 hours') AS d_6_24h,
               count(*) FILTER (WHERE delay >= interval '24 hours' AND delay < interval '72 hours') AS d_1_3d,
               count(*) FILTER (WHERE delay >= interval '72 hours') AS d_gt3d
        FROM day_delay GROUP BY profile
    ) d ON d.profile = p.profile
),
srcs AS (
    SELECT p.profile, coalesce(s.n, 0) AS n
    FROM profiles p
    LEFT JOIN (
        SELECT profile, count(DISTINCT source) FILTER (WHERE source <> '') AS n
        FROM pts_win GROUP BY profile
    ) s ON s.profile = p.profile
),
out AS (
    SELECT p.profile, p.schema_name, 'totals' AS section, v.bucket, v.n::numeric AS n, NULL::bigint AS total
    FROM profiles p
    JOIN nsum s ON s.profile = p.profile
    LEFT JOIN (SELECT profile, count(*) AS n FROM live_nights GROUP BY profile) ln ON ln.profile = p.profile
    LEFT JOIN (SELECT profile, count(*) AS n FROM hr_days GROUP BY profile) hd ON hd.profile = p.profile
    CROSS JOIN LATERAL (VALUES ('sleep_nights_in_window', coalesce(ln.n, 0)), ('hr_days_in_window', coalesce(hd.n, 0)), ('complete_weeks', s.weeks)) AS v(bucket, n)
    UNION ALL
    SELECT p.profile, p.schema_name, 'sleep_nights_per_week', v.bucket, v.n::numeric, s.weeks
    FROM profiles p JOIN nsum s ON s.profile = p.profile
    CROSS JOIN LATERAL (VALUES ('>=5', s.b_5p), ('3-4', s.b_3_4), ('1-2', s.b_1_2), ('0', s.b_0)) AS v(bucket, n)
    UNION ALL
    SELECT p.profile, p.schema_name, 'sleep_nights_per_week', v.bucket, v.n::numeric, NULL::bigint
    FROM profiles p JOIN nsum s ON s.profile = p.profile
    CROSS JOIN LATERAL (VALUES ('min', s.mn), ('median', s.med), ('max', s.mx)) AS v(bucket, n)
    UNION ALL
    SELECT p.profile, p.schema_name, 'sleep_gap_days', v.bucket, v.n::numeric, g.total
    FROM profiles p JOIN gsum g ON g.profile = p.profile
    CROSS JOIN LATERAL (VALUES ('2', g.g_2), ('3-6', g.g_3_6), ('7-13', g.g_7_13), ('>=14', g.g_14p)) AS v(bucket, n)
    UNION ALL
    SELECT p.profile, p.schema_name, 'hr_days_per_week', v.bucket, v.n::numeric, h.weeks
    FROM profiles p JOIN hsum h ON h.profile = p.profile
    CROSS JOIN LATERAL (VALUES ('>=5', h.b_5p), ('3-4', h.b_3_4), ('1-2', h.b_1_2), ('0', h.b_0)) AS v(bucket, n)
    UNION ALL
    SELECT p.profile, p.schema_name, 'hr_days_per_week', v.bucket, v.n::numeric, NULL::bigint
    FROM profiles p JOIN hsum h ON h.profile = p.profile
    CROSS JOIN LATERAL (VALUES ('min', h.mn), ('median', h.med), ('max', h.mx)) AS v(bucket, n)
    UNION ALL
    SELECT p.profile, p.schema_name, 'sync_delay_by_day', v.bucket, v.n::numeric, d.total
    FROM profiles p JOIN dsum d ON d.profile = p.profile
    CROSS JOIN LATERAL (VALUES ('<6h', d.d_lt6h), ('6-24h', d.d_6_24h), ('1-3d', d.d_1_3d), ('>3d', d.d_gt3d)) AS v(bucket, n)
    UNION ALL
    SELECT p.profile, p.schema_name, 'distinct_sources', 'count', s.n::numeric, NULL::bigint
    FROM profiles p JOIN srcs s ON s.profile = p.profile
)
SELECT profile, schema_name, section, bucket, n, total,
       CASE WHEN total > 0 THEN round(100.0 * n / total, 1) END AS pct
FROM out
ORDER BY length(profile), profile, section, bucket;
$gen$,
    (SELECT string_agg(format('(%L,%L)', profile, schema_name), ', ' ORDER BY profile) FROM reg),
    (SELECT string_agg(format(
        'SELECT %L::text AS profile, %L::text AS schema_name, p.metric_name, p.source, p.origin, p.qty, p.received_at, p.date FROM %I.metric_points p WHERE p.quality = ''ok'' AND left(p.date, 10) >= (current_date - 91)::text',
        profile, schema_name, schema_name), ' UNION ALL ' ORDER BY profile) FROM reg)
) AS generated \gexec
