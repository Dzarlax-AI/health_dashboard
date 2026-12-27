package storage

import (
	"errors"
	"time"
)

// parseMetricDate accepts the formats observed in metric_points.date.
// Apple Health export uses "2006-01-02 15:04:05 -0700"; the Go time package
// recognises this with the layout below. We also accept RFC3339 just in case.
func parseMetricDate(s string) (time.Time, error) {
	layouts := []string{
		"2006-01-02 15:04:05 -0700",
		"2006-01-02 15:04:05 -07:00",
		time.RFC3339,
	}
	var lastErr error
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		} else {
			lastErr = err
		}
	}
	return time.Time{}, lastErr
}

// ValidateIngestMetricTime accepts the timestamp formats used by metric readers
// and the legacy date-only representation of day summaries.
func ValidateIngestMetricTime(value string) error {
	var timestamp time.Time
	var err error
	if len(value) == len(time.DateOnly) {
		timestamp, err = time.Parse(time.DateOnly, value)
	} else {
		timestamp, err = parseMetricDate(value)
	}
	if err != nil {
		return err
	}
	if timestamp.Year() == 0 {
		return errors.New("PostgreSQL does not accept year zero")
	}
	if len(value) > len(time.DateOnly) && value[len(value)-1] != 'Z' {
		_, offset := timestamp.Zone()
		if offset <= -16*60*60 || offset >= 16*60*60 || value[len(value)-2:] == "60" {
			return errors.New("invalid metric time zone offset")
		}
	}
	return nil
}
