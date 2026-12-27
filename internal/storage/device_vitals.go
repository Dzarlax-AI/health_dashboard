package storage

import (
	"context"
	"sort"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// Channels of grid_device_nights that the day insight reads besides heart rate, HRV and sleep.
const (
	nightChannelResp  = "resp"
	nightChannelSpO2  = "spo2"
	nightChannelWrist = "wrist"
)

var deviceVitalRowsSQL = "SELECT p.date, p.channel, p.source, p.value, p.method, p.picked FROM (" +
	dbtmetrics.NightDevicePickSQL("(SELECT * FROM grid_device_nights WHERE date BETWEEN $1::text AND $2::text AND channel = ANY($3))",
		"(SELECT date, source FROM grid_lead_device WHERE role = 'night' AND date BETWEEN $1::text AND $2::text)", "$1::text", "$2::text") +
	") p ORDER BY p.date, p.channel, p.picked DESC, p.source COLLATE \"C\""

type deviceVital struct {
	Date, Source string
	Value        float64
	Picked       bool
	Method       string
}

// deviceVitals reads the nights of from..to of the given channels by device. ok is
// false when the table does not cover them; the caller then reads the raw points.
func (s *DB) deviceVitals(ctx context.Context, from, to string, channels ...string) (map[string][]deviceVital, bool, error) {
	ok, err := s.deviceNightsCover(ctx, from, to)
	if err != nil || !ok {
		return nil, false, err
	}
	rows, err := s.pool.Query(ctx, deviceVitalRowsSQL, from, to, channels)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := map[string][]deviceVital{}
	for rows.Next() {
		var channel string
		var v deviceVital
		if err := rows.Scan(&v.Date, &channel, &v.Source, &v.Value, &v.Method, &v.Picked); err != nil {
			return nil, false, err
		}
		out[channel] = append(out[channel], v)
	}
	return out, true, rows.Err()
}

// nightTemperatures is the wrist temperature of each night of from..to, by the device
// the monitor tile reads; the day value of one device where no pass has built the nights.
func (s *DB) nightTemperatures(ctx context.Context, from, to string) (map[string]float64, error) {
	vitals, ok, err := s.deviceVitals(ctx, from, to, nightChannelWrist)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	if ok {
		for _, v := range vitals[nightChannelWrist] {
			if v.Picked {
				out[v.Date] = v.Value
			}
		}
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT date, value FROM (`+rawDayValuesSQL(rawDayPoints("substring(date,1,10) BETWEEN $2 AND $3"))+`) v`,
		WristTemperatureMetric, from, to)
	if err != nil {
		return nil, err
	}
	return collectDatedFloats(rows)
}

// oneDevice keeps the nights of the device the latest night is read from, the ones
// another device led included: a shift between two devices is not a shift of the person.
func oneDevice(nights []deviceVital) []deviceVital {
	var anchor *deviceVital
	for i := range nights {
		if n := &nights[i]; n.Picked && (anchor == nil || n.Date > anchor.Date) {
			anchor = n
		}
	}
	if anchor == nil {
		return nil
	}
	var out []deviceVital
	for _, n := range nights {
		if n.Source == anchor.Source {
			out = append(out, n)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}

// The stored resting heart rate of every device (the values the daily cache picks
// from), the device to read first: the one the latest day's value comes from
// (daily_source_value: watch, ring, then by name). $1..$2 dates.
var deviceRestingRowsSQL = `SELECT r.date, r.source, r.value FROM grid_device_nights r
	 WHERE r.channel = 'rhr' AND r.value > 0 AND r.date BETWEEN $1::text AND $2::text
	 ORDER BY r.date DESC,
	          CASE (` + dbtmetrics.DeviceKindSQL("r.source") + `) WHEN 'watch' THEN 0 WHEN 'ring' THEN 1 ELSE 2 END, r.source COLLATE "C"`

// oneDeviceRestingHR puts the resting heart rate of one device on every row, the one
// the latest day is read from: the window is compared with itself, and two devices differ by several bpm. Days that
// device did not measure have no value. A window of one device is left as it is, and so
// is one with a day the device pass has not stored: the device of its value is not known.
func (s *DB) oneDeviceRestingHR(ctx context.Context, rows []dailyScoreRow) error {
	if len(rows) == 0 {
		return nil
	}
	found, err := s.pool.Query(ctx, deviceRestingRowsSQL, rows[len(rows)-1].date, rows[0].date)
	if err != nil {
		return err
	}
	defer found.Close()
	anchor, several := "", false
	values, stored := map[string]*float64{}, map[string]bool{}
	for found.Next() {
		var date, source string
		var value float64
		if err := found.Scan(&date, &source, &value); err != nil {
			return err
		}
		stored[date] = true
		if anchor == "" {
			anchor = source
		}
		if source != anchor {
			several = true
			continue
		}
		values[date] = &value
	}
	if err := found.Err(); err != nil || !several {
		return err
	}
	for _, row := range rows {
		if row.rhr != nil && !stored[row.date] {
			return nil
		}
	}
	for i := range rows {
		rows[i].rhr = values[rows[i].date]
	}
	return nil
}
