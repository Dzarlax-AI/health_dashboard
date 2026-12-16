package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/grid_hourly_measured_v1.sql
var gridHourlyMeasuredMacro string

//go:embed macros/grid_daily_measured_v1.sql
var gridDailyMeasuredMacro string

// GridHourlyMeasuredSQL renders the measured hours of the unified grid.
// stepHours are physical step hours (hour, utc_offset, source, avg_val);
// hours are hourly_metrics rows; hrPoints are heart_rate metric_points
// (date, qty, quality); ingest exposes (date, origin); tz is a SQL text
// expression naming the tenant time zone.
func GridHourlyMeasuredSQL(stepHours, hours, hrPoints, ingest, tz string) string {
	body := macroBody(stripJinjaComments(gridHourlyMeasuredMacro))
	return strings.NewReplacer("{{ step_hours }}", stepHours, "{{ hours }}", hours,
		"{{ hr_points }}", hrPoints, "{{ ingest }}", ingest, "{{ tz }}", tz).Replace(body)
}

// GridDailyMeasuredSQL rolls measured hours (GridHourlyMeasuredSQL rows) into days.
func GridDailyMeasuredSQL(hourly string) string {
	return strings.ReplaceAll(macroBody(stripJinjaComments(gridDailyMeasuredMacro)), "{{ hourly }}", hourly)
}

//go:embed macros/grid_night_z_v1.sql
var gridNightZMacro string

// GridNightZSQL renders the night vitals z of every wake date in obs
// (date, channel 'hr'|'hrv', value, cohort, quality).
func GridNightZSQL(obs string) string {
	return strings.ReplaceAll(macroBody(stripJinjaComments(gridNightZMacro)), "{{ obs }}", obs)
}

//go:embed macros/grid_daily_baselines_v1.sql
var gridDailyBaselinesMacro string

//go:embed macros/grid_hourly_load_v1.sql
var gridHourlyLoadMacro string

// GridDailyBaselinesSQL renders the activity baselines of every date in dates
// (date) from measured days (daily) and hours (hourly).
func GridDailyBaselinesSQL(daily, hourly, dates string) string {
	return strings.NewReplacer("{{ daily }}", daily, "{{ hourly }}", hourly, "{{ dates }}", dates).
		Replace(macroBody(stripJinjaComments(gridDailyBaselinesMacro)))
}

// GridHourlyLoadSQL renders load_v1 at the end of every measured hour.
func GridHourlyLoadSQL(hourly, baselines string) string {
	return strings.NewReplacer("{{ hourly }}", hourly, "{{ baselines }}", baselines).
		Replace(macroBody(stripJinjaComments(gridHourlyLoadMacro)))
}

//go:embed macros/grid_daily_composites_v1.sql
var gridDailyCompositesMacro string

// GridDailyCompositesSQL joins the end-of-day load and the night vitals of every date in dates.
func GridDailyCompositesSQL(dates, load, night string) string {
	return strings.NewReplacer("{{ dates }}", dates, "{{ load }}", load, "{{ night }}", night).
		Replace(macroBody(stripJinjaComments(gridDailyCompositesMacro)))
}
