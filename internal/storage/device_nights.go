package storage

import (
	"context"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// deviceNightsRuleVersion identifies how grid_device_nights rows are built: the
// night of every device by the queries that read the owner's night, and the day's
// resting heart rate of every device. Version 2 takes sleep from the stages only
// (never the length of an episode) and stores the device's own norm
// (device_norm_v1). Nothing reads the table yet (plan
// 2026-12-22-lead-device-and-norms.md, stage 2).
const deviceNightsRuleVersion = 2

// leadDeviceRuleVersion identifies grid_lead_device (lead_device_v1).
const leadDeviceRuleVersion = 1

// leadDeviceWindowDays is how many days before a date its lead reads.
const leadDeviceWindowDays = 27

func deviceNightsIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 13 {
		return ""
	}
	if v.Grid < 14 {
		return "\ndevice_nights=1"
	}
	return fmt.Sprintf("\ndevice_nights=%d\nlead_device=%d", deviceNightsRuleVersion, leadDeviceRuleVersion)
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
// stages, or the reason there are none; quality says whether it told the stages
// apart (staged) or only sleep from waking (unspecified). Another channel has a row only with a
// value, so a capability the device lacks is not a gap, and none when the
// device's own sleep is implausibly short or long. $1..$2 wake dates,
// $3..$4 point days, $5 device, $6 today, $7 rule version.
var deviceNightVitalsSQL = deviceNightScopeSQL("$5::text", "$1::text", "$2::text", "$3::text", "$4::text") + `, vitals AS MATERIALIZED (
		SELECT v.*, v.wake_date >= $6::text AS provisional,
		       (` + dbtmetrics.CompletedNightDurationAssessmentSQL("coalesce(v.asleep_hours, v.window_hours)::float8") + `) AS sleep_assessment
		  FROM (` + dbtmetrics.DeviceNightVitalsLiveSQL("$1::text", "$2::text", "$3::text", "$4::text") + `) v
	)` + deviceNightsInsert + `
	SELECT wake_date, 'sleep', $5::text, profile_epoch, owner_source,
	       CASE WHEN night_reason IS NULL AND asleep_hours > 0 THEN asleep_hours::float8 END, NULL::int, NULL::float8,
	       CASE WHEN night_reason IS NULL AND asleep_hours > 0 THEN CASE window_basis WHEN 'staged' THEN 'staged' ELSE 'unspecified' END END,
	       CASE WHEN night_reason IS NOT NULL THEN night_reason WHEN asleep_hours IS NULL THEN 'no_stages' WHEN sleep_assessment <> 'plausible' THEN 'sleep_' || sleep_assessment END,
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
	return s.rebuildDeviceNormsAndLead(ctx, from, last)
}

// usableDeviceNightsSQL is the rows of grid_device_nights of first..last that
// count as a measurement.
func usableDeviceNightsSQL(first, last string) string {
	return "(select date, channel, source, epoch, value from grid_device_nights where reason is null and value > 0 and date between " +
		sqlTextLiteral(first) + " and " + sqlTextLiteral(last) + ")"
}

// rebuildDeviceNormsAndLead stores the norm next to each device night of
// from..last and the leading device of each date. The lead continues from the
// stored state of the day before, so history must be built in order.
func (s *DB) rebuildDeviceNormsAndLead(ctx context.Context, from, last string) error {
	if _, err := s.pool.Exec(ctx, `UPDATE grid_device_nights d SET norm_nights = q.n, norm_fresh = q.fresh, norm_mean = q.mean, norm_sd = q.sd, norm_reason = q.reason
		FROM (`+dbtmetrics.DeviceNormSQL(usableDeviceNightsSQL(subtractDays(from, gridNightBaselineDays), last))+`) q
		WHERE d.date = q.date AND d.channel = q.channel AND d.source = q.source AND d.date >= $1`, from); err != nil {
		return fmt.Errorf("device norms %s..%s: %w", from, last, err)
	}
	preferred, err := readPreferredSleepSource(ctx, s.pool)
	if err != nil {
		return err
	}
	lead := dbtmetrics.LeadDeviceSQL(usableDeviceNightsSQL(subtractDays(from, leadDeviceWindowDays), last),
		"(select to_char(x,'YYYY-MM-DD') as date from generate_series("+sqlTextLiteral(from)+"::date,"+sqlTextLiteral(last)+"::date,interval '1 day') x)",
		"(select * from grid_lead_device where date = "+sqlTextLiteral(subtractDays(from, 1))+")",
		"(select 'night'::text as role, "+sqlTextLiteral(preferred)+"::text as source)")
	if _, err := s.pool.Exec(ctx, `INSERT INTO grid_lead_device (date, role, source, reason, auto_source, candidate, candidate_days, rule_version, computed_at)
		SELECT date, role, source, reason, auto_source, candidate, candidate_days, `+fmt.Sprint(leadDeviceRuleVersion)+`, now() FROM (`+lead+`) l`); err != nil {
		return fmt.Errorf("lead device %s..%s: %w", from, last, err)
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
