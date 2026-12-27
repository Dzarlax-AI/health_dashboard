package storage

import (
	"context"
	"fmt"

	"health-receiver/internal/health"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// nightDevicePickRuleVersion identifies night_device_pick_v1: which device each
// channel of a night is read from. Version 2 picks breathing, SpO2 and wrist
// temperature too; heart rate, HRV and sleep are picked as in version 1.
// Version 3 reads an implausible night by its stages, not by the total sent.
const nightDevicePickRuleVersion = 3

// nightChannelSleep is the hours asleep of a night as one device recorded them.
const nightChannelSleep = "sleep"

// readinessNightOther is the same night by a device that was not picked: it only
// enters the series and the baseline of that device.
type readinessNightOther struct {
	Channel string
	readinessNightChannel
}

var deviceNightRowsSQL = "SELECT p.date, p.channel, p.source, p.epoch, p.value, p.method, coalesce(p.n,0), coalesce(p.hours_hit,0), coalesce(p.coverage,0), coalesce(p.window_hours,0), coalesce(p.quality,''), coalesce(p.points_version,''), p.picked, " +
	"coalesce((SELECT bool_or(c.capture_completeness = 'partial') FROM completed_night_sleep c WHERE c.wake_date = p.date), false) FROM (" +
	dbtmetrics.NightDevicePickSQL("(SELECT * FROM grid_device_nights WHERE date BETWEEN $3::text AND $2::text)",
		"(SELECT date, source FROM grid_lead_device WHERE role = 'night' AND date BETWEEN $1::text AND $2::text)", "$1::text", "$2::text") +
	") p WHERE p.channel IN ('hr','hrv','sleep') ORDER BY p.date, p.channel, p.picked DESC, p.source COLLATE \"C\""

// deviceNightsCover reports whether the stored device nights answer every wake
// date of from..to: built by this rule, without holes, and no night newer than the last date
// they were built for. first is the earliest date a reader's picks depend on.
func (s *DB) deviceNightsCover(ctx context.Context, first, to string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT coalesce((SELECT max(date) FROM grid_lead_device WHERE role = 'night') >= $2::text
		OR ((SELECT max(date) FROM grid_lead_device WHERE role = 'night') >= $1::text
		    AND NOT EXISTS (SELECT 1 FROM completed_night_sleep WHERE wake_date <= $2::text
		                       AND wake_date > (SELECT max(date) FROM grid_lead_device WHERE role = 'night'))), false)
		AND NOT EXISTS (SELECT 1 FROM completed_night_sleep c WHERE c.wake_date BETWEEN $1::text AND $2::text
		                   AND c.wake_date <= (SELECT max(date) FROM grid_lead_device WHERE role = 'night')
		                   AND NOT EXISTS (SELECT 1 FROM grid_lead_device l WHERE l.role = 'night' AND l.date = c.wake_date))
		AND NOT EXISTS (SELECT 1 FROM grid_device_nights WHERE date BETWEEN $1::text AND $2::text AND rule_version <> $3)`,
		first, to, deviceNightsRuleVersion).Scan(&ok)
	return ok, err
}

// deviceNights reads the nights of from..to from grid_device_nights. ok is false
// when the table does not cover them (a profile no pass has built, or a history
// that is being rebuilt); the caller then computes the owner's nights.
func (s *DB) deviceNights(ctx context.Context, from, to string) (map[string]*readinessNightRow, bool, error) {
	first := subtractDays(from, readinessNightWindowDays-1)
	ok, err := s.deviceNightsCover(ctx, first, to)
	if err != nil || !ok {
		return nil, false, err
	}
	rows, err := s.pool.Query(ctx, deviceNightRowsSQL, from, to, first)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := map[string]*readinessNightRow{}
	for rows.Next() {
		var date, channel, quality string
		var c readinessNightChannel
		var windowHours float64
		var picked, provisional bool
		if err := rows.Scan(&date, &channel, &c.Source, &c.Epoch, &c.Value, &c.Method, &c.N, &c.HoursHit, &c.Coverage,
			&windowHours, &quality, &c.Points, &picked, &provisional); err != nil {
			return nil, false, err
		}
		r := out[date]
		if r == nil {
			r = &readinessNightRow{Date: date, Provisional: provisional}
			out[date] = r
		}
		if !picked {
			r.Others = append(r.Others, readinessNightOther{Channel: channel, readinessNightChannel: c})
			continue
		}
		switch channel {
		case health.NightChannelHR:
			r.HR = &c
			r.WindowHours = windowHours
		case health.NightChannelHRV:
			r.HRV, r.HRVQuality = &c, quality
			if r.HR == nil {
				r.WindowHours = windowHours
			}
		case nightChannelSleep:
			r.Sleep = &c
		default:
			return nil, false, fmt.Errorf("device night channel %q", channel)
		}
	}
	return out, true, rows.Err()
}

// channel is the picked value of one channel; nil without one.
func (r *readinessNightRow) channel(name string) *readinessNightChannel {
	switch {
	case r == nil:
	case name == health.NightChannelHR:
		return r.HR
	case name == health.NightChannelHRV:
		return r.HRV
	case name == nightChannelSleep:
		return r.Sleep
	}
	return nil
}

// ofCohort is the night of the cohort of anchor (device, epoch, method), picked or
// not. Sleep is compared by device alone: its total stands in for a night without
// stages.
func (r *readinessNightRow) ofCohort(name string, anchor *readinessNightChannel) *readinessNightChannel {
	same := func(c *readinessNightChannel) bool {
		return anchor.sameCohort(c) || name == nightChannelSleep && c != nil && c.Source == anchor.Source
	}
	if r == nil || anchor == nil {
		return nil
	}
	if c := r.channel(name); same(c) {
		return c
	}
	for i := range r.Others {
		if r.Others[i].Channel == name && same(&r.Others[i].readinessNightChannel) {
			return &r.Others[i].readinessNightChannel
		}
	}
	return nil
}

// sleepReadinessSeries is the sleep series of the device the night of date is read from:
// its nights date..date-29, newest first, one entry per calendar day (nil without a
// night). It is nil when the date has no sleep value.
func sleepReadinessSeries(nights map[string]*readinessNightRow, date string) []*float64 {
	anchor := nights[date].channel(nightChannelSleep)
	if anchor == nil {
		return nil
	}
	out := make([]*float64, readinessNightWindowDays)
	for i := range out {
		if c := nights[subtractDays(date, i)].ofCohort(nightChannelSleep, anchor); c != nil {
			v := c.Value
			out[i] = &v
		}
	}
	return out
}

// presentValues drops the days without a value: readiness reads its sleep by position.
func presentValues(series []*float64) []float64 {
	var out []float64
	for _, v := range series {
		if v != nil {
			out = append(out, *v)
		}
	}
	return out
}

// nightsCarrySleep reports whether the nights came from the device table, so sleep
// is read from them and not from the day totals.
func nightsCarrySleep(nights map[string]*readinessNightRow) bool {
	for _, r := range nights {
		if r.Sleep != nil {
			return true
		}
	}
	return false
}
