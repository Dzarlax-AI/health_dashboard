package storage

import (
	"context"
	"fmt"
	"time"

	"health-receiver/internal/health"
)

// devicePeriodAsleepSQL is the time asleep of one device inside noon-to-noon periods,
// by its own stages: overlapping stages count once and time awake is taken out, naps
// included. $1 wake dates, $2 their devices, $3 time zone.
var devicePeriodAsleepSQL = `
	WITH period AS (
		SELECT d.wake_date, d.source, ((d.wake_date::date - 1) + time '12:00') AT TIME ZONE $3 AS s_at,
		       (d.wake_date::date + time '12:00') AT TIME ZONE $3 AS e_at
		  FROM unnest($1::text[], $2::text[]) d(wake_date, source)
	), stage AS (
		SELECT p.wake_date, m.metric_name,
		       tstzrange(greatest(i.s_at, p.s_at), least(i.s_at + (m.qty::text::numeric * 3600) * interval '1 second', p.e_at), '[)') AS r
		  FROM period p
		  JOIN metric_points m ON m.source = p.source
		 CROSS JOIN LATERAL (SELECT ` + metricInstantSQL("m.date") + ` AT TIME ZONE 'UTC' AS s_at) i
		 WHERE m.metric_name IN ('sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake')
		   AND substring(m.date,1,10) BETWEEN (p.wake_date::date - 2)::text AND (p.wake_date::date + 1)::text
		   AND m.quality = 'ok' AND m.qty > 0 AND m.qty < 24
		   AND lower(m.units) IN ('h','hr','hrs','hour','hours')
		   AND NOT (COALESCE(m.origin,'live') <> 'apple_health_xml' AND substring(m.date,12,8) = '00:00:00')
		   AND i.s_at < p.e_at AND i.s_at + (m.qty::text::numeric * 3600) * interval '1 second' > p.s_at
	), cover AS (
		SELECT wake_date, coalesce(range_agg(r) FILTER (WHERE metric_name <> 'sleep_awake'), '{}'::tstzmultirange)
		     - coalesce(range_agg(r) FILTER (WHERE metric_name = 'sleep_awake'), '{}'::tstzmultirange) AS asleep
		  FROM stage GROUP BY wake_date
	)
	SELECT c.wake_date, lower(u), upper(u) FROM cover c CROSS JOIN LATERAL unnest(c.asleep) u ORDER BY 1, 2`

// periodsOfLeadingDevice replaces the episodes of every period the phone sent from
// another device than the one the night is read from (it sends those of the longest
// sleeper) by the time asleep of that device. A period without episodes is filled the
// same way. Where the device nights or its stages are missing the phone's episodes stay.
func (s *DB) periodsOfLeadingDevice(ctx context.Context, from, to string, loc *time.Location, episodes []health.CompletedSleepEpisode) ([]health.CompletedSleepEpisode, error) {
	nights, ok, err := s.deviceVitals(ctx, subtractDays(from, readinessNightWindowDays-1), to, nightChannelSleep)
	if err != nil || !ok {
		return episodes, err
	}
	period := func(at time.Time) string { // the noon-to-noon period an instant belongs to
		local := at.In(loc)
		if local.Hour() >= 12 {
			return addDaysText(local.Format(isoDate), 1)
		}
		return local.Format(isoDate)
	}
	sent := map[string]map[string]bool{}
	for _, e := range episodes {
		d := period(e.Start)
		if sent[d] == nil {
			sent[d] = map[string]bool{}
		}
		sent[d][e.Source] = true
	}
	var dates, devices []string
	for _, n := range nights[nightChannelSleep] {
		if n.Picked && n.Method == "stages" && n.Date >= from && (len(sent[n.Date]) != 1 || !sent[n.Date][n.Source]) {
			dates, devices = append(dates, n.Date), append(devices, n.Source)
		}
	}
	if len(dates) == 0 {
		return episodes, nil
	}
	rows, err := s.pool.Query(ctx, devicePeriodAsleepSQL, dates, devices, loc.String())
	if err != nil {
		return nil, fmt.Errorf("sleep periods by device: %w", err)
	}
	defer rows.Close()
	source := map[string]string{}
	for i, d := range dates {
		source[d] = devices[i]
	}
	own := map[string][]health.CompletedSleepEpisode{}
	for rows.Next() {
		var d string
		e := health.CompletedSleepEpisode{CaptureState: health.SleepBalanceCoverageComplete, DurationAssessment: health.NightDurationPlausible}
		if err := rows.Scan(&d, &e.Start, &e.End); err != nil {
			return nil, err
		}
		e.Source = source[d]
		e.ID = fmt.Sprintf("server:%s:%03d", d, len(own[d]))
		own[d] = append(own[d], e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]health.CompletedSleepEpisode, 0, len(episodes))
	for _, e := range episodes {
		if own[period(e.Start)] == nil {
			out = append(out, e)
		}
	}
	for _, d := range dates {
		out = append(out, own[d]...)
	}
	return out, nil
}

// withFinishedNights adds the periods the phone has not closed yet although their night
// is over (over_at of grid_sleep_days) and read from stages: the night counts at once,
// from the device's own stages (periodsOfLeadingDevice). After noon the closed period of
// the phone takes its place, so a later nap is counted once and only then.
func (s *DB) withFinishedNights(ctx context.Context, from, to string, coverage []health.SleepBalanceCoverage) ([]health.SleepBalanceCoverage, error) {
	closed := make(map[string]bool, len(coverage))
	for _, c := range coverage {
		closed[c.WakeDate] = true
	}
	rows, err := s.pool.Query(ctx, `SELECT date FROM grid_sleep_days
		WHERE date BETWEEN $1 AND $2 AND method = 'stages' AND night_hours > 0 AND over_at <= now() ORDER BY date`, from, to)
	if err != nil {
		return nil, fmt.Errorf("finished nights: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			return nil, fmt.Errorf("finished nights: %w", err)
		}
		if !closed[date] {
			coverage = append(coverage, health.SleepBalanceCoverage{WakeDate: date, CaptureState: health.SleepBalanceCoverageComplete, CoverageGeneration: "night"})
		}
	}
	return coverage, rows.Err()
}
