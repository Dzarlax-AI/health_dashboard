package storage

import (
	"context"
	"fmt"
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// deviceNightsRuleVersion identifies how grid_device_nights rows are built: the
// night of every device by the queries that read the owner's night, and the day's
// resting heart rate of every device. Version 2 takes sleep from the stages only
// (never the length of an episode) and stores the device's own norm
// (device_norm_v1). Version 3 adds what a night receipt carries and the sleep total
// the device sent (sent_hours), also for dates without a night. Readiness, energy,
// illness and the monitor read the table (device_night_reader.go; plan
// 2026-12-22-lead-device-and-norms.md, stage 3). Version 4 adds the wrist
// temperature (channel wrist); the day insight reads its vitals here (device_vitals.go).
// Version 5 keeps the moments asleep of a sleep row (asleep), from which grid_sleep_days
// tells the night from the naps.
// Version 6 counts a night the episodes give no window for (a pause of one to three hours,
// no episodes, no night sent) from the device's own stages (stage_night_v1).
const deviceNightsRuleVersion = 6

// sleepDaysRuleVersion identifies grid_sleep_days (sleep_day_v1). Version 2 writes 0
// for a stage a night did not have when its device records that stage.
// Version 3 has a row for every date with sleep, the times of falling asleep and waking
// (sleep_at, wake_at) and the time the night is over (night_state_v1).
const sleepDaysRuleVersion = 3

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
	if v.Grid < 15 {
		return "\ndevice_nights=2\nlead_device=1"
	}
	if v.Grid < 16 {
		return "\ndevice_nights=3\nlead_device=1\nnight_pick=1"
	}
	return fmt.Sprintf("\ndevice_nights=%d\nlead_device=%d\nnight_pick=%d\nsleep_days=%d", deviceNightsRuleVersion, leadDeviceRuleVersion, nightDevicePickRuleVersion, sleepDaysRuleVersion)
}

// baselineDeviceNightsIdentityText is the device nights in the identity of the
// phase that writes them since grid rule 15; before, the grid phase did.
func baselineDeviceNightsIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 15 {
		return ""
	}
	return deviceNightsIdentityText(v)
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
	INSERT INTO grid_device_nights (date, channel, source, epoch, window_source, value, n, coverage, quality, reason, provisional, rule_version, computed_at, hours_hit, window_hours, points_version)`

// Every night a device recorded has a sleep row: the hours asleep by the device's own
// stages, or the reason there are none; quality says whether it told the stages
// apart (staged) or only sleep from waking (unspecified). Another channel has a row only with a
// value, so a capability the device lacks is not a gap, and none when the
// device's own sleep is implausibly short or long. $1..$2 wake dates,
// $3..$4 point days, $5 device, $6 today, $7 rule version.
var deviceNightVitalsSQL = deviceNightScopeSQL("$5::text", "$1::text", "$2::text", "$3::text", "$4::text") + `, vitals AS MATERIALIZED (
		SELECT v.*, v.wake_date >= $6::text AS provisional,
		       (` + dbtmetrics.CompletedNightDurationAssessmentSQL("coalesce(v.asleep_hours, v.window_hours)::float8") + `) AS sleep_assessment
		  FROM (` + "SELECT d.*, (SELECT sum(extract(epoch FROM upper(u) - lower(u))) / 3600.0 FROM unnest(d.asleep) u) AS asleep_hours FROM (" +
	dbtmetrics.DeviceNightVitalsLiveSQL("$1::text", "$2::text", "$3::text", "$4::text") + `) d) v
	)` + strings.Replace(deviceNightsInsert, "points_version)", "points_version, asleep)", 1) + `
	SELECT wake_date, 'sleep', $5::text, profile_epoch, owner_source,
	       CASE WHEN night_reason IS NULL AND asleep_hours > 0 THEN asleep_hours::float8 END, NULL::int, NULL::float8,
	       CASE WHEN night_reason IS NULL AND asleep_hours > 0 THEN CASE window_basis WHEN 'staged' THEN 'staged' ELSE 'unspecified' END END,
	       CASE WHEN night_reason IS NOT NULL THEN night_reason WHEN asleep_hours IS NULL THEN 'no_stages' WHEN sleep_assessment <> 'plausible' THEN 'sleep_' || sleep_assessment END,
	       provisional, $7::int, now(), NULL::int, window_hours::float8, NULL::text, asleep FROM vitals WHERE owner_source = $5::text
	UNION ALL
	SELECT wake_date, 'hr', $5::text, hr_epoch, owner_source, hr_value, hr_n::int, hr_coverage, NULL, NULL, provisional, $7::int, now(), hr_hours_hit::int, window_hours::float8, hr_points_version, NULL::tstzmultirange
	  FROM vitals WHERE hr_value IS NOT NULL AND (owner_source <> $5::text OR sleep_assessment = 'plausible')
	UNION ALL
	SELECT wake_date, 'hrv', $5::text, hrv_epoch, owner_source, hrv_value, hrv_n::int, hrv_coverage, hrv_quality, NULL, provisional, $7::int, now(), hrv_hours_hit::int, window_hours::float8, hrv_points_version, NULL::tstzmultirange
	  FROM vitals WHERE hrv_value IS NOT NULL AND (owner_source <> $5::text OR sleep_assessment = 'plausible')`

// Runs after the vitals of the same nights, whose sleep rows it reads.
// $1..$2 wake dates, $3 metrics, $4 device, $5 today, $6 rule version, $7..$8 point days.
var deviceNightPointsSQL = deviceNightScopeSQL("$4::text", "$1::text", "$2::text", "$7::text", "$8::text") + deviceNightsInsert + `
	SELECT wake_date, CASE metric_name WHEN '` + InsightNightSpO2 + `' THEN 'spo2' ELSE 'resp' END, $4::text, ` + profileEpochSQL("wake_date") + `,
	       (SELECT n.source FROM completed_night_sleep n WHERE n.wake_date = q.wake_date),
	       avg(qty), count(*)::int, NULL, NULL, NULL, wake_date >= $5::text, $6::int, now(), NULL, NULL, NULL
	  FROM (` + nightWindowObservedPointsSQL + `) q
	 WHERE NOT EXISTS (SELECT 1 FROM grid_device_nights s WHERE s.date = q.wake_date AND s.channel = 'sleep' AND s.source = $4::text
	                      AND s.reason IN ('sleep_outlier','sleep_unknown'))
	 GROUP BY wake_date, metric_name`

// The wrist temperature of the night: Apple Health writes one sample a night, stamped
// at its start, so it is read over the coverage window (WristTemperatureMetric) and the
// last sample stands. Parameters as in deviceNightPointsSQL.
var deviceNightWristSQL = deviceNightScopeSQL("$4::text", "$1::text", "$2::text", "$7::text", "$8::text") + deviceNightsInsert + `
	SELECT wake_date, 'wrist', $4::text, ` + profileEpochSQL("wake_date") + `,
	       (SELECT n.source FROM completed_night_sleep n WHERE n.wake_date = q.wake_date),
	       (array_agg(qty ORDER BY ord DESC))[1], count(*)::int, NULL, NULL, NULL, wake_date >= $5::text, $6::int, now(), NULL, NULL, NULL
	  FROM (SELECT p.*, row_number() OVER () AS ord FROM (` + nightCoverObservedPointsSQL + `) p) q
	 WHERE NOT EXISTS (SELECT 1 FROM grid_device_nights s WHERE s.date = q.wake_date AND s.channel = 'sleep' AND s.source = $4::text
	                      AND s.reason IN ('sleep_outlier','sleep_unknown'))
	 GROUP BY wake_date`

// $1..$2 dates, $3 today, $4 rule version.
var deviceRestingHRSQL = deviceNightsInsert + `
	SELECT date, 'rhr', source, ` + profileEpochSQL("date") + `, NULL, avg_val::real::float8, NULL, NULL, NULL, NULL, date >= $3::text, $4::int, now(), NULL, NULL, NULL
	  FROM (` + dbtmetrics.DailySourceRowsSQL("hourly_metrics",
	"metric_name = 'resting_heart_rate' and substring(hour,1,10) between $1::text and $2::text") + `) r
	 WHERE avg_val > 0`

// The hours asleep each device sent for a date: the main night (night_sleep_total), as
// sleep_day_v1 reads it, or the day total where it sent no night apart, or none where it
// sent only stages. A date without a night of that device gets a row
// that says so. $1..$2 dates,
// $3 today, $4 rule version, $5 time zone.
var deviceSentSleepSQL = `
	INSERT INTO grid_device_nights (date, channel, source, epoch, reason, provisional, rule_version, computed_at, sent_hours)
	SELECT q.date, 'sleep', q.source, ` + profileEpochSQL("q.date") + `, 'no_night', q.date >= $3::text, $4::int, now(), q.hours
	  FROM (SELECT date, source, coalesce(max(night), sum(hours)) AS hours FROM (
	        SELECT substring(date,1,10) AS date, source, sum(qty ORDER BY qty)::float8 AS hours, NULL::float8 AS night FROM metric_points
	         WHERE metric_name = 'sleep_total' AND qty > 0 AND quality = 'ok' AND substring(date,1,10) BETWEEN $1::text AND $2::text
	           AND ` + dbtmetrics.KeepSleepPointSQL() + `
	         GROUP BY 1, 2
	        UNION
	        SELECT date, source, NULL, hours FROM ` + sentSleepSQL("$1::text", "$2::text") + ` sent WHERE hours IS NOT NULL
	        UNION
	        SELECT to_char(((` + metricInstantSQL("date") + `) at time zone 'UTC' + qty * interval '1 hour') at time zone $5::text, 'YYYY-MM-DD'), source, NULL, NULL FROM metric_points
	         WHERE metric_name IN ` + sleepSegmentMetricsSQL + ` AND qty > 0 AND qty < 24 AND quality = 'ok' AND length(date) > 10
	           AND substring(date,1,10) BETWEEN to_char($1::text::date - 2, 'YYYY-MM-DD') AND to_char($2::text::date + 1, 'YYYY-MM-DD')) u
	        WHERE date BETWEEN $1::text AND $2::text GROUP BY date, source) q
	ON CONFLICT (date, channel, source) DO UPDATE SET sent_hours = excluded.sent_hours`

// deviceNightSpanDates bounds one statement: nights do not depend on each other,
// and the point joins grow with nights times points.
const deviceNightSpanDates = 32

// refreshDeviceNights replaces the device nights, their norms and the leading device
// of from..to. The baseline phase runs it, so every later phase of the same run
// (stress signals, history scores, the grid) reads finished nights.
func (s *DB) refreshDeviceNights(ctx context.Context, from, to string) error {
	today := s.TodayContext(ctx)
	last := min(to, today)
	for _, table := range []string{"grid_device_nights", "grid_lead_device", "grid_sleep_days"} {
		if _, err := s.pool.Exec(ctx, "DELETE FROM "+table+" WHERE date BETWEEN $1 AND $2", from, to); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	if from > last {
		return nil
	}
	if err := s.rebuildDeviceNights(ctx, from, last, today); err != nil {
		return err
	}
	// A night begins on the evening before: what the day before from took for a nap
	// until this night arrived is part of it now.
	before := subtractDays(from, 1)
	return s.rebuildSleepDays(ctx, before, before)
}

// recentDeviceNightDays bounds what a foreground refresh fills or repairs around the newest leading device.
const recentDeviceNightDays = 60

// refreshRecentDeviceNights is refreshDeviceNights for one date of a foreground
// refresh, so a new night is read at once and not after the next pass. It fills
// the dates since the last pass, because the leading device is decided in order;
// a profile whose history no pass has built is left to that pass.
func (s *DB) refreshRecentDeviceNights(ctx context.Context, date string) error {
	return s.runCacheTransaction(ctx, func(unit *DB) error {
		var newest *string
		if err := unit.pool.QueryRow(ctx, `SELECT max(date) FROM grid_lead_device`).Scan(&newest); err != nil {
			return fmt.Errorf("newest leading device: %w", err)
		}
		if newest == nil {
			return nil
		}
		if date > addDaysText(*newest, recentDeviceNightDays) {
			return nil // the history is still being built
		}
		if err := unit.refreshDeviceNights(ctx, min(date, addDaysText(*newest, 1)), date); err != nil {
			return err
		}
		if date >= *newest || date < subtractDays(*newest, recentDeviceNightDays) {
			return nil
		}
		// A late night changes the norms and the lead of the dates after it; an older one is left to the repair pass.
		next := addDaysText(date, 1)
		for _, table := range []string{"grid_lead_device", "grid_sleep_days"} {
			if _, err := unit.pool.Exec(ctx, "DELETE FROM "+table+" WHERE date BETWEEN $1 AND $2", next, *newest); err != nil {
				return fmt.Errorf("clear later leads: %w", err)
			}
		}
		return unit.rebuildDeviceNormsAndLead(ctx, next, *newest)
	})
}

// rebuildDeviceNights writes grid_device_nights of from..last; the caller has
// cleared the range.
func (s *DB) rebuildDeviceNights(ctx context.Context, from, last, today string) error {
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil {
		return fmt.Errorf("device nights: %w", err)
	}
	for start := from; start <= last; start = addDaysText(start, deviceNightSpanDates) {
		if err := s.rebuildDeviceNightSpan(ctx, start, min(addDaysText(start, deviceNightSpanDates-1), last), today); err != nil {
			return err
		}
	}
	if _, err := s.pool.Exec(ctx, deviceRestingHRSQL, from, last, today, deviceNightsRuleVersion); err != nil {
		return fmt.Errorf("device resting heart rate: %w", err)
	}
	if _, err := s.pool.Exec(ctx, deviceSentSleepSQL, from, last, today, deviceNightsRuleVersion, loc.String()); err != nil {
		return fmt.Errorf("device sleep totals: %w", err)
	}
	if err := s.fillStageNights(ctx, from, last); err != nil {
		return err
	}
	return s.rebuildDeviceNormsAndLead(ctx, from, last)
}

// fillStageNights gives the sleep rows of from..last without a night the one their
// stages tell. An implausibly short or long night keeps the reason that says so, and is
// asked again: an afternoon nap must not stand for the night slept after it.
func (s *DB) fillStageNights(ctx context.Context, from, last string) error {
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil {
		return fmt.Errorf("stage nights: %w", err)
	}
	lit := sqlTextLiteral
	for start := from; start <= last; start = addDaysText(start, deviceNightSpanDates) {
		end := min(addDaysText(start, deviceNightSpanDates-1), last)
		rows := "(select date, source from grid_device_nights where channel = 'sleep' and (value is null or reason = 'sleep_outlier') and date between " + lit(start) + " and " + lit(end) + ")"
		if _, err := s.pool.Exec(ctx, `UPDATE grid_device_nights d SET value = q.hours, asleep = q.asleep, quality = q.quality, window_source = d.source,
			reason = CASE WHEN q.assessment <> 'plausible' THEN 'sleep_' || q.assessment END
			FROM (SELECT n.*, `+dbtmetrics.CompletedNightDurationAssessmentSQL("n.hours")+` AS assessment
			        FROM (`+dbtmetrics.StageNightSQL(rows, "metric_points", lit(start), lit(end), lit(loc.String()))+`) n) q
			WHERE d.channel = 'sleep' AND d.date = q.date AND d.source = q.source`); err != nil {
			return fmt.Errorf("stage nights %s..%s: %w", start, end, err)
		}
	}
	return nil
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
	return s.rebuildSleepDays(ctx, from, last)
}

func (s *DB) rebuildDeviceNightSpan(ctx context.Context, from, last, today string) error {
	fromDay, toDay := subtractDays(from, 3), addDaysText(last, 2)
	rows, err := s.pool.Query(ctx, `SELECT source FROM night_sleep_coverage_commitments WHERE wake_date BETWEEN $1 AND $2
		UNION SELECT source FROM completed_night_sleep WHERE wake_date BETWEEN $1 AND $2
		UNION SELECT source FROM hourly_metrics WHERE metric_name = ANY($3) AND substring(hour,1,10) BETWEEN $4 AND $5
		ORDER BY 1`, from, last, []string{"heart_rate", "heart_rate_variability", InsightNightRespiratoryRate, InsightNightSpO2, WristTemperatureMetric},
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
		if _, err := s.pool.Exec(ctx, deviceNightWristSQL, from, last, []string{WristTemperatureMetric},
			device, today, deviceNightsRuleVersion, fromDay, toDay); err != nil {
			return fmt.Errorf("device night wrist temperature: %w", err)
		}
	}
	return nil
}
