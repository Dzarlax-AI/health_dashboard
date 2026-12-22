package storage

import (
	"context"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// deviceNightsRuleVersion identifies how grid_device_nights rows are built: the
// night of every device by the queries that read the owner's night, and the day's
// resting heart rate of every device. Nothing reads the table yet (plan
// 2026-12-22-lead-device-and-norms.md, stage 1).
const deviceNightsRuleVersion = 1

func deviceNightsIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 13 {
		return ""
	}
	return fmt.Sprintf("\ndevice_nights=%d", deviceNightsRuleVersion)
}

// deviceNightScopeSQL shadows the two tables the night queries read with the
// slice of one device, so that device owns every night it recorded and the
// queries themselves stay the ones the owner's night uses. A device's night is
// its own coverage commitment; without one it is the stored night: its own, or
// the owner's window for a device that measured but recorded no sleep (a watch
// beside a phone that keeps the sleep schedule).
// The duration check of the stored night judges the total the phone sent, which
// may count overlapping stages twice, so it is left to the sleep row here.
// Inside a CTE of the same name the table name still means the table.
func deviceNightScopeSQL(source, from, to, fromDay, toDay string) string {
	return `WITH completed_night_sleep AS (
		SELECT c.wake_date, c.source, c.source_epoch, c.capture_completeness, 'plausible'::text AS duration_assessment,
		       c.covered_interval_start, c.covered_interval_end, c.observed_at
		  FROM night_sleep_coverage_commitments c
		 WHERE c.source = ` + source + ` AND c.wake_date BETWEEN ` + from + ` AND ` + to + `
		UNION ALL
		SELECT n.wake_date, n.source, n.source_epoch, n.capture_completeness, n.duration_assessment,
		       n.covered_interval_start, n.covered_interval_end, n.observed_at
		  FROM completed_night_sleep n
		 WHERE n.wake_date BETWEEN ` + from + ` AND ` + to + `
		   AND NOT EXISTS (SELECT 1 FROM night_sleep_coverage_commitments c WHERE c.wake_date = n.wake_date AND c.source = ` + source + `)
	), metric_points AS NOT MATERIALIZED (
		SELECT * FROM metric_points
		 WHERE (source = ` + source + ` OR metric_name IN ('sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake'))
		   AND substring(date,1,10) BETWEEN ` + fromDay + ` AND ` + toDay + `
	)`
}

// profileEpochSQL is the profile epoch of a date, as readiness_night_vitals_v1 resolves it.
func profileEpochSQL(date string) string {
	return `coalesce((SELECT e.epoch_id FROM source_epochs e WHERE e.kind = 'source_epoch' AND e.confirmed
		AND e.start_date <= ` + date + ` AND (e.end_date IS NULL OR e.end_date >= ` + date + `)
		ORDER BY e.start_date DESC LIMIT 1), 'unknown')`
}

const deviceNightsInsert = `
	INSERT INTO grid_device_nights (date, channel, source, epoch, window_source, value, n, coverage, quality, reason, provisional, rule_version, computed_at)`

// Every night a device recorded has a sleep row: the hours asleep by the device's own
// stages, or the reason there are none. Another channel has a row only with a
// value, so a capability the device lacks is not a gap, and none when the
// device's own sleep is implausibly short or long. $1..$2 wake dates,
// $3..$4 point days, $5 device, $6 today, $7 rule version.
var deviceNightVitalsSQL = deviceNightScopeSQL("$5::text", "$1::text", "$2::text", "$3::text", "$4::text") + `, vitals AS MATERIALIZED (
		SELECT v.*, v.wake_date >= $6::text AS provisional,
		       (` + dbtmetrics.CompletedNightDurationAssessmentSQL("v.window_hours::float8") + `) AS sleep_assessment
		  FROM (` + dbtmetrics.ReadinessNightVitalsLiveSQL("$1::text", "$2::text", "$3::text", "$4::text") + `) v
	)` + deviceNightsInsert + `
	SELECT wake_date, 'sleep', $5::text, profile_epoch, owner_source,
	       CASE WHEN night_reason IS NULL AND window_hours > 0 THEN window_hours::float8 END, NULL::int, NULL::float8, window_basis,
	       CASE WHEN night_reason IS NOT NULL THEN night_reason WHEN sleep_assessment <> 'plausible' THEN 'sleep_' || sleep_assessment END,
	       provisional, $7::int, now() FROM vitals WHERE owner_source = $5::text
	UNION ALL
	SELECT wake_date, 'hr', $5::text, hr_epoch, owner_source, hr_value, hr_n::int, hr_coverage, NULL, NULL, provisional, $7::int, now()
	  FROM vitals WHERE hr_value IS NOT NULL AND (owner_source <> $5::text OR sleep_assessment = 'plausible')
	UNION ALL
	SELECT wake_date, 'hrv', $5::text, hrv_epoch, owner_source, hrv_value, hrv_n::int, hrv_coverage, hrv_quality, NULL, provisional, $7::int, now()
	  FROM vitals WHERE hrv_value IS NOT NULL AND (owner_source <> $5::text OR sleep_assessment = 'plausible')`

// Runs after the vitals of the same nights, whose sleep rows it reads.
// $1..$2 wake dates, $3 metrics, $4 device, $5 today, $6 rule version, $7..$8 point days.
var deviceNightPointsSQL = deviceNightScopeSQL("$4::text", "$1::text", "$2::text", "$7::text", "$8::text") + deviceNightsInsert + `
	SELECT wake_date, CASE metric_name WHEN '` + InsightNightSpO2 + `' THEN 'spo2' ELSE 'resp' END, $4::text, ` + profileEpochSQL("wake_date") + `,
	       (SELECT n.source FROM completed_night_sleep n WHERE n.wake_date = q.wake_date),
	       avg(qty), count(*)::int, NULL, NULL, NULL, wake_date >= $5::text, $6::int, now()
	  FROM (` + nightWindowObservedPointsSQL + `) q
	 WHERE NOT EXISTS (SELECT 1 FROM grid_device_nights s WHERE s.date = q.wake_date AND s.channel = 'sleep' AND s.source = $4::text
	                      AND s.reason IN ('sleep_outlier','sleep_unknown'))
	 GROUP BY wake_date, metric_name`

// $1..$2 dates, $3 today, $4 rule version.
var deviceRestingHRSQL = deviceNightsInsert + `
	SELECT date, 'rhr', source, ` + profileEpochSQL("date") + `, NULL, avg_val::real::float8, NULL, NULL, NULL, NULL, date >= $3::text, $4::int, now()
	  FROM (` + dbtmetrics.DailySourceRowsSQL("hourly_metrics",
	"metric_name = 'resting_heart_rate' and substring(hour,1,10) between $1::text and $2::text") + `) r
	 WHERE avg_val > 0`

// deviceNightSpanDates bounds one statement: nights do not depend on each other,
// and the point joins grow with nights times points.
const deviceNightSpanDates = 32

// rebuildDeviceNights writes grid_device_nights of from..last inside the grid
// transaction; the caller has cleared the range.
func (s *DB) rebuildDeviceNights(ctx context.Context, from, last, today string) error {
	for start := from; start <= last; start = addDaysText(start, deviceNightSpanDates) {
		if err := s.rebuildDeviceNightSpan(ctx, start, min(addDaysText(start, deviceNightSpanDates-1), last), today); err != nil {
			return err
		}
	}
	if _, err := s.pool.Exec(ctx, deviceRestingHRSQL, from, last, today, deviceNightsRuleVersion); err != nil {
		return fmt.Errorf("device resting heart rate: %w", err)
	}
	return nil
}

func (s *DB) rebuildDeviceNightSpan(ctx context.Context, from, last, today string) error {
	fromDay, toDay := subtractDays(from, 3), addDaysText(last, 2)
	rows, err := s.pool.Query(ctx, `SELECT source FROM night_sleep_coverage_commitments WHERE wake_date BETWEEN $1 AND $2
		UNION SELECT source FROM completed_night_sleep WHERE wake_date BETWEEN $1 AND $2
		UNION SELECT source FROM hourly_metrics WHERE metric_name = ANY($3) AND substring(hour,1,10) BETWEEN $4 AND $5
		ORDER BY 1`, from, last, []string{"heart_rate", "heart_rate_variability", InsightNightRespiratoryRate, InsightNightSpO2},
		fromDay, toDay)
	if err != nil {
		return fmt.Errorf("device nights: %w", err)
	}
	var devices []string
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			rows.Close()
			return fmt.Errorf("device nights: %w", err)
		}
		devices = append(devices, source)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("device nights: %w", err)
	}
	for _, device := range devices {
		if _, err := s.pool.Exec(ctx, deviceNightVitalsSQL, from, last, fromDay, toDay,
			device, today, deviceNightsRuleVersion); err != nil {
			return fmt.Errorf("device night vitals: %w", err)
		}
		if _, err := s.pool.Exec(ctx, deviceNightPointsSQL, from, last, []string{InsightNightRespiratoryRate, InsightNightSpO2},
			device, today, deviceNightsRuleVersion, fromDay, toDay); err != nil {
			return fmt.Errorf("device night points: %w", err)
		}
	}
	return nil
}
