package storage

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// NightMetricPoint is one raw ok-quality reading inside the main-sleep window
// of one night, keyed by the wake date. Go only snapshots the points into the
// insight_day receipt (night_points); the overnight mean is calculated by dbt
// (insight_night_vitals_v1).
type NightMetricPoint struct {
	WakeDate string
	Metric   string
	Value    float64
}

// Metrics that insight_day/1 reads over the main-sleep night window rather than
// as a daily mean (owner decision 2026-12-06): the same night as the sleep
// duration tile.
const (
	InsightNightRespiratoryRate = "respiratory_rate"
	InsightNightSpO2            = "blood_oxygen_saturation"
)

// nightWindowPointsSQLWith selects the ok-quality points inside the main sleep
// session of each completed night that passes the filter. completed_sleep_episode holds the
// night in parts split by awakenings of seconds to minutes, so the complete
// episodes of the night's source and source epoch (an episode left from
// another epoch is stale) are joined across gaps of at most 30 minutes and the
// longest session wins (ties to the earliest start). Its half-open interval
// [start, end), awakenings included, is the window, not the night's
// covered_interval, which is the tenant-local noon-to-noon coverage window and
// would let daytime readings in. A night without an episode yields no point.
// The point
// instant is the indexed UTC wall time of idx_points_metric_instant, so the
// comparison is authoritative whatever offset the date text was written with.
// Points are not averaged: each reading inside the night is returned once. SpO2
// comes from one device a night (oxygen_device); other metrics keep every
// source. A UTC ("+0000") rendering and a local-offset rendering of one observation (same metric, source, units, quantity and UTC
// instant) are one reading, as in aggregate contract 6: the nonzero-offset
// rendering, then the bytewise-first date, is the one counted. A distinct
// quantity, unit or source at the same instant stays distinct. NULL quantities
// are skipped.
// nightObservedPredicate is the morning (observed) night filter: a plausible
// night counts while the app still marks it partial (the noon-to-noon coverage
// window has not closed), as in readiness formula 5
// (readiness_night_vitals_v1). Implausible nights stay out.
const nightObservedPredicate = `n.capture_completeness IN ('complete','partial') AND n.duration_assessment = 'plausible'`

// nightWindowObservedPointsSQL is the same window for a morning snapshot taken
// before the phone confirmed the night (claim eligibility is 'ineligible' until
// then): plausible complete or partial nights are accepted whatever their
// finalization state. A partial night without stored episodes takes the parts
// from the night source's stage points like readiness_night_vitals_v1 (stage
// intervals inside the covered interval) and joins them by the same 30 minute
// rule; stored episodes win as soon as the complete night arrives. A night whose
// stored episodes all belong to another source (the app sends the longest
// sleeper's) is read the same way, from its own source's stages.
var nightWindowObservedPointsSQL = nightWindowPointsSQLWith(nightObservedPredicate, true)

// nightMainSessionSQL is the WITH chain ending in main_session (wake_date,
// start_at, end_at): the main sleep session of each night with a wake date in
// [from, to], which are SQL parameters.
func nightMainSessionSQL(nightPredicate string, provisional bool, from, to string) string {
	between := `BETWEEN ` + from + ` AND ` + to
	fromStages := `EXISTS (SELECT 1 FROM completed_sleep_episode f WHERE f.wake_date = n.wake_date AND f.source <> n.source
		                AND f.capture_state = 'complete' AND f.end_at > f.start_at)`
	if provisional {
		fromStages = `(n.capture_completeness = 'partial' OR ` + fromStages + `)`
	}
	// Stage rows are intervals: start = the stored instant, length = qty hours.
	// A local-midnight whole-second live row is a day summary, not an interval.
	provisionalPart := `, prov_part AS (
		SELECT n.wake_date, ` + metricInstantSQL("p.date") + ` AS s_at,
		       ` + metricInstantSQL("p.date") + ` + (p.qty::text::numeric * 3600) * interval '1 second' AS e_at
		  FROM completed_night_sleep n
		  JOIN metric_points p ON p.source = n.source
		 WHERE ` + nightPredicate + `
		   AND ` + fromStages + `
		   AND n.wake_date ` + between + `
		   AND n.covered_interval_start IS NOT NULL AND n.covered_interval_end > n.covered_interval_start
		   AND NOT EXISTS (SELECT 1 FROM stored_part x WHERE x.wake_date = n.wake_date)
		   AND p.metric_name IN ('sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake')
		   AND substring(p.date,1,10) BETWEEN ((n.covered_interval_start AT TIME ZONE 'UTC')::date - 1)::text
		                                  AND ((n.covered_interval_end AT TIME ZONE 'UTC')::date + 1)::text
		   AND p.quality = 'ok' AND p.qty > 0 AND p.qty < 24
		   AND lower(p.units) IN ('h','hr','hrs','hour','hours')
		   AND NOT (COALESCE(p.origin,'live') <> 'apple_health_xml' AND substring(p.date,12,8) = '00:00:00')
		   AND ` + metricInstantSQL("p.date") + ` IS NOT NULL
		   AND ` + metricInstantSQL("p.date") + ` >= (n.covered_interval_start AT TIME ZONE 'UTC')
		   AND ` + metricInstantSQL("p.date") + ` <  (n.covered_interval_end AT TIME ZONE 'UTC')
	)`
	return `
	WITH stored_part AS (
		SELECT n.wake_date, e.start_at AT TIME ZONE 'UTC' AS s_at, e.end_at AT TIME ZONE 'UTC' AS e_at
		  FROM completed_night_sleep n
		  JOIN completed_sleep_episode e
		    ON e.wake_date = n.wake_date AND e.source = n.source AND e.source_epoch = n.source_epoch
		   AND e.capture_state = 'complete'
		 WHERE ` + nightPredicate + `
		   AND n.wake_date ` + between + `
		   AND e.end_at > e.start_at
	)` + provisionalPart + `, part_gap AS (
		SELECT wake_date, s_at, e_at,
		       max(e_at) OVER (PARTITION BY wake_date ORDER BY s_at, e_at ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS prior_end
		  FROM (SELECT * FROM stored_part UNION ALL SELECT * FROM prov_part) p
	), part_session AS (
		SELECT wake_date, s_at, e_at,
		       sum(CASE WHEN prior_end IS NULL OR s_at > prior_end + interval '30 minutes' THEN 1 ELSE 0 END)
		           OVER (PARTITION BY wake_date ORDER BY s_at, e_at ROWS UNBOUNDED PRECEDING) AS session
		  FROM part_gap
	), main_session AS (
		SELECT DISTINCT ON (wake_date) wake_date, start_at, end_at
		  FROM (SELECT wake_date, min(s_at) AS start_at, max(e_at) AS end_at
		          FROM part_session GROUP BY wake_date, session) s
		 ORDER BY wake_date, end_at - start_at DESC, start_at
	)`
}

func nightWindowPointsSQLWith(nightPredicate string, provisional bool) string {
	return nightMainSessionSQL(nightPredicate, provisional, "$1", "$2") + `, night_reading AS (
		SELECT DISTINCT ON (m.wake_date, p.metric_name, COALESCE(p.source,''), p.units, p.qty, ` + metricInstantSQL("p.date") + `)
		       m.wake_date, p.metric_name, p.date, p.qty::float8 AS qty, COALESCE(p.source,'') AS source
		  FROM main_session m
		  JOIN metric_points p
		    ON p.metric_name = ANY($3::text[])
		   AND ` + metricInstantSQL("p.date") + ` >= m.start_at
		   AND ` + metricInstantSQL("p.date") + ` <  m.end_at
		 WHERE p.quality = 'ok' AND p.qty IS NOT NULL
		 ORDER BY m.wake_date, p.metric_name, COALESCE(p.source,''), p.units, p.qty, ` + metricInstantSQL("p.date") + `,
		          substring(p.date,22,4) = '0000', p.date COLLATE "C"
	), oxygen_device AS (
		-- Devices disagree on SpO2, so one gives the night: the owner of the
		-- sleep, else a watch, a ring, then the rest.
		SELECT DISTINCT ON (r.wake_date) r.wake_date, r.source
		  FROM night_reading r
		  JOIN completed_night_sleep n ON n.wake_date = r.wake_date
		 WHERE r.metric_name = '` + InsightNightSpO2 + `'
		 GROUP BY r.wake_date, r.source, n.source
		 ORDER BY r.wake_date, r.source = n.source DESC,
		          CASE (` + dbtmetrics.DeviceKindSQL("r.source") + `) WHEN 'watch' THEN 0 WHEN 'ring' THEN 1 ELSE 2 END,
		          count(*) DESC, r.source COLLATE "C"
	)
	SELECT d.wake_date, d.metric_name, d.qty
	  FROM night_reading d
	 WHERE d.metric_name <> '` + InsightNightSpO2 + `'
	    OR EXISTS (SELECT 1 FROM oxygen_device o WHERE o.wake_date = d.wake_date AND o.source = d.source)
	 ORDER BY d.wake_date, d.metric_name, ` + metricInstantSQL("d.date") + `, d.qty`
}

// WristTemperatureMetric is the one night vital not read from the main
// episode window: Apple Health writes one sleeping wrist temperature per night
// and stamps it at the start of the sleep period (often 23:00 or bedtime),
// hours before the longest continuous episode starts. It is read over the
// night's tenant-local noon-to-noon coverage window instead.
const WristTemperatureMetric = "wrist_temperature"

// nightCoverPointsSQLWith selects the ok-quality points of the requested
// metrics inside each night's covered_interval (one night row per wake date,
// the latest observed), deduplicated and ordered like nightWindowPointsSQLWith.
// A night without a coverage interval yields no point.
func nightCoverPointsSQLWith(nightPredicate string) string {
	return `
	WITH night AS (
		SELECT DISTINCT ON (n.wake_date) n.wake_date, n.covered_interval_start AS start_at, n.covered_interval_end AS end_at
		  FROM completed_night_sleep n
		 WHERE ` + nightPredicate + `
		   AND n.wake_date BETWEEN $1 AND $2
		   AND n.covered_interval_start IS NOT NULL AND n.covered_interval_end > n.covered_interval_start
		 ORDER BY n.wake_date, n.observed_at DESC
	)
	SELECT d.wake_date, d.metric_name, d.qty
	  FROM (
		SELECT DISTINCT ON (m.wake_date, p.metric_name, COALESCE(p.source,''), p.units, p.qty, ` + metricInstantSQL("p.date") + `)
		       m.wake_date, p.metric_name, p.date, p.qty::float8 AS qty
		  FROM night m
		  JOIN metric_points p
		    ON p.metric_name = ANY($3::text[])
		   AND ` + metricInstantSQL("p.date") + ` >= (m.start_at AT TIME ZONE 'UTC')
		   AND ` + metricInstantSQL("p.date") + ` <  (m.end_at AT TIME ZONE 'UTC')
		 WHERE p.quality = 'ok' AND p.qty IS NOT NULL
		 ORDER BY m.wake_date, p.metric_name, COALESCE(p.source,''), p.units, p.qty, ` + metricInstantSQL("p.date") + `,
		          substring(p.date,22,4) = '0000', p.date COLLATE "C"
	  ) d
	 ORDER BY d.wake_date, d.metric_name, ` + metricInstantSQL("d.date") + `, d.qty`
}

var (
	nightCoverObservedPointsSQL = nightCoverPointsSQLWith(nightObservedPredicate)
)

// NightWindowObservedMetricPoints returns the raw points of the requested metrics for the
// nights with wake dates in [fromWake, toWake], in time order within a night. The last
// night may still go on (see nightWindowObservedPointsSQL).
func (s *DB) NightWindowObservedMetricPoints(ctx context.Context, fromWake, toWake string, metrics ...string) ([]NightMetricPoint, error) {
	return s.nightWindowMetricPoints(ctx, nightWindowObservedPointsSQL, nightCoverObservedPointsSQL, fromWake, toWake, metrics)
}

// nightWindowMetricPoints reads the wrist temperature over the coverage window
// and every other metric over the main episode, then merges them by wake date
// and metric, keeping each metric's time order within a night.
func (s *DB) nightWindowMetricPoints(ctx context.Context, episodeQuery, coverQuery, fromWake, toWake string, metrics []string) ([]NightMetricPoint, error) {
	var episodeMetrics, coverMetrics []string
	for _, m := range metrics {
		if m == WristTemperatureMetric {
			coverMetrics = append(coverMetrics, m)
		} else {
			episodeMetrics = append(episodeMetrics, m)
		}
	}
	var out []NightMetricPoint
	for _, part := range []struct {
		query   string
		metrics []string
	}{{episodeQuery, episodeMetrics}, {coverQuery, coverMetrics}} {
		if len(part.metrics) == 0 {
			continue
		}
		points, err := s.queryNightMetricPoints(ctx, part.query, fromWake, toWake, part.metrics)
		if err != nil {
			return nil, err
		}
		out = append(out, points...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].WakeDate != out[j].WakeDate {
			return out[i].WakeDate < out[j].WakeDate
		}
		return out[i].Metric < out[j].Metric
	})
	return out, nil
}

func (s *DB) queryNightMetricPoints(ctx context.Context, query, fromWake, toWake string, metrics []string) ([]NightMetricPoint, error) {
	rows, err := s.pool.Query(ctx, query, fromWake, toWake, metrics)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NightMetricPoint
	for rows.Next() {
		var m NightMetricPoint
		if err := rows.Scan(&m.WakeDate, &m.Metric, &m.Value); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MonitorSeriesPoint is one day of a monitor tile's series, keyed by the date
// the monitor itself uses (the wake date for night vitals).
type MonitorSeriesPoint struct {
	Date  string
	Value float64
}

// Monitor tile keys whose history MonitorSeries can return.
var monitorSeriesKeys = map[string]bool{
	"resting_hr": true, "hrv": true, "respiratory_rate": true, "wrist_temp": true, "spo2": true,
}

// IsMonitorSeriesKey reports whether key is a monitor tile with a day series.
func IsMonitorSeriesKey(key string) bool { return monitorSeriesKeys[key] }

// MonitorSeries returns the per-day values of one monitor tile over
// [from, to], read from the same sources as the insight_day monitor:
// heart rate and HRV are those of the night (wake date); breathing
// and SpO2 are the means of the main-sleep window readings per wake date; the
// wrist temperature is the last sleeping sample of the night. A day without a
// value has no point (never zero).
//
// With the device nights at hand a night vital is the value of the device the
// night is read from, as on the tile.
func (s *DB) MonitorSeries(ctx context.Context, key, from, to string) ([]MonitorSeriesPoint, error) {
	if channel := map[string]string{"respiratory_rate": nightChannelResp, "spo2": nightChannelSpO2, "wrist_temp": nightChannelWrist}[key]; channel != "" {
		vitals, ok, err := s.deviceVitals(ctx, from, to, channel)
		if err != nil {
			return nil, err
		}
		if ok {
			var out []MonitorSeriesPoint
			for _, v := range vitals[channel] {
				if v.Picked {
					out = append(out, MonitorSeriesPoint{Date: v.Date, Value: v.Value})
				}
			}
			return out, nil
		}
	}
	if key == "respiratory_rate" || key == "spo2" || key == "wrist_temp" {
		_, ok, err := s.storedNightRange(ctx, from, to)
		if err != nil {
			return nil, err
		}
		if ok {
			return s.storedMonitorSeries(ctx, key, from, to)
		}
	}
	switch key {
	case "resting_hr", "hrv":
		// The night series the tile reads, not the day's resting heart rate and HRV.
		channel := health.NightChannelHR
		if key == "hrv" {
			channel = health.NightChannelHRV
		}
		nights, err := s.StoredNightSeriesContext(ctx, from, to)
		if err != nil {
			return nil, err
		}
		day, err := time.Parse(time.DateOnly, from)
		if err != nil {
			return nil, err
		}
		var out []MonitorSeriesPoint
		for date := from; date <= to; date = day.Format(time.DateOnly) {
			if o := nights.Observation(date, channel); o != nil && o.Value > 0 {
				out = append(out, MonitorSeriesPoint{Date: date, Value: o.Value})
			}
			day = day.AddDate(0, 0, 1)
		}
		if len(out) > 0 {
			return out, nil
		}
		return s.dayValuesWithoutNights(ctx, key, channel, from, to)
	case "respiratory_rate", "spo2":
		metric := InsightNightRespiratoryRate
		if key == "spo2" {
			metric = InsightNightSpO2
		}
		rows, err := s.pool.Query(ctx,
			`SELECT wake_date, avg(qty)::float8 FROM (`+nightWindowObservedPointsSQL+`) q GROUP BY wake_date ORDER BY wake_date`,
			from, to, []string{metric})
		if err != nil {
			return nil, err
		}
		return scanMonitorSeries(rows)
	case "wrist_temp":
		points, err := s.NightWindowObservedMetricPoints(ctx, from, to, "wrist_temperature")
		if err != nil {
			return nil, err
		}
		var out []MonitorSeriesPoint
		for _, p := range points { // time order within a night: the last one stays
			if n := len(out); n > 0 && out[n-1].Date == p.WakeDate {
				out[n-1].Value = p.Value
				continue
			}
			out = append(out, MonitorSeriesPoint{Date: p.WakeDate, Value: p.Value})
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown monitor series %q", key)
}

// dayValuesWithoutNights is the day's own series for a person who never had a night value of
// the channel: the tile has no number to disagree with, and what is measured is shown. With
// any night value it is empty: a chart never mixes the two metrics.
func (s *DB) dayValuesWithoutNights(ctx context.Context, key, channel, from, to string) ([]MonitorSeriesPoint, error) {
	col := "rhr_avg"
	if key == "hrv" {
		col = "hrv_avg"
	}
	rows, err := s.pool.Query(ctx, `select date, `+col+` from daily_scores where date between $1 and $2 and `+col+` > 0
		and not exists (select 1 from grid_device_nights where channel = $3 and value > 0) order by date`, from, to, channel)
	if err != nil {
		return nil, err
	}
	return scanMonitorSeries(rows)
}

// storedMonitorSeries is MonitorSeries of a night metric over the rows of the
// grid pass: the mean of the stored night points, or the last temperature.
func (s *DB) storedMonitorSeries(ctx context.Context, key, from, to string) ([]MonitorSeriesPoint, error) {
	query := `select date, wrist_points[cardinality(wrist_points)] from grid_daily_nights
		where date between $1 and $2 and cardinality(wrist_points) > 0 order by date`
	if key != "wrist_temp" {
		col := "resp_points"
		if key == "spo2" {
			col = "spo2_points"
		}
		query = `select date, (select avg(v) from unnest(` + col + `) v) from grid_daily_nights
			where date between $1 and $2 and cardinality(` + col + `) > 0 order by date`
	}
	rows, err := s.pool.Query(ctx, query, from, to)
	if err != nil {
		return nil, err
	}
	return scanMonitorSeries(rows)
}

func scanMonitorSeries(rows pgx.Rows) ([]MonitorSeriesPoint, error) {
	defer rows.Close()
	var out []MonitorSeriesPoint
	for rows.Next() {
		var p MonitorSeriesPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
