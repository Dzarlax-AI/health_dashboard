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
// (date, channel 'hr'|'hrv', value, cohort, quality, picked). A date is judged by its
// picked row; the rows of the other devices only enter the baselines of their cohorts.
func GridNightZSQL(obs string) string {
	return strings.NewReplacer("{{ obs }}", obs, "{{ picked }}", "t.picked").Replace(macroBody(stripJinjaComments(gridNightZMacro)))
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

//go:embed macros/energy_bank_drain_v1.sql
var energyBankDrainMacro string

//go:embed macros/energy_bank_step_v1.sql
var energyBankStepMacro string

// EnergyBankDrainSQL is the energy_bank_v3 day drain as one expression over
// caller-owned SQL expressions.
func EnergyBankDrainSQL(activeKcal, hrLoad, alphaFactor, beta, stressEnabled string) string {
	return "(" + strings.NewReplacer("{{ active_kcal }}", activeKcal, "{{ hr_load }}", hrLoad,
		"{{ alpha_factor }}", alphaFactor, "{{ beta }}", beta, "{{ stress_enabled }}", stressEnabled).
		Replace(macroBody(stripJinjaComments(energyBankDrainMacro))) + ")"
}

// EnergyBankStepSQL is one energy_bank_v3 day step (revision 6+) as an expression.
func EnergyBankStepSQL(incoming, quality, drain string) string {
	return "(" + strings.NewReplacer("{{ incoming }}", incoming, "{{ quality }}", quality, "{{ drain }}", drain).
		Replace(macroBody(stripJinjaComments(energyBankStepMacro))) + ")"
}

//go:embed macros/grid_hour_hr_estimate_v1.sql
var gridHourHREstimateMacro string

//go:embed macros/grid_rest_hour_v1.sql
var gridRestHourMacro string

//go:embed macros/grid_rest_baseline_v1.sql
var gridRestBaselineMacro string

//go:embed macros/grid_stress_hour_z_v1.sql
var gridStressHourZMacro string

//go:embed macros/grid_day_stress_v1.sql
var gridDayStressMacro string

//go:embed macros/grid_stress_p90_v1.sql
var gridStressP90Macro string

//go:embed macros/grid_stress_spine_v1.sql
var gridStressSpineMacro string

// GridHourHREstimateSQL renders the heart-rate estimate of every hour of every
// awake window (date, awake_start, awake_end) from heart_rate points
// (date, qty, quality); tz is a SQL text expression naming the tenant zone.
func GridHourHREstimateSQL(hrPoints, windows, tz string) string {
	return strings.NewReplacer("{{ hr_points }}", hrPoints, "{{ windows }}", windows, "{{ tz }}", tz).
		Replace(macroBody(stripJinjaComments(gridHourHREstimateMacro)))
}

// GridRestHourSQL renders every hour slot of every awake window with its rest
// flag and exclusion flags.
func GridRestHourSQL(estimates, windows, stepHours, workouts, tz string) string {
	return strings.NewReplacer("{{ estimates }}", estimates, "{{ windows }}", windows,
		"{{ step_hours }}", stepHours, "{{ workouts }}", workouts, "{{ tz }}", tz).
		Replace(macroBody(stripJinjaComments(gridRestHourMacro)))
}

// GridRestBaselineSQL renders the rest heart-rate baseline of every date in
// dates (date) from completed rest hours (date, hr_est).
func GridRestBaselineSQL(rest, dates string) string {
	return strings.NewReplacer("{{ rest }}", rest, "{{ dates }}", dates).
		Replace(macroBody(stripJinjaComments(gridRestBaselineMacro)))
}

// GridStressHourZSQL adds z to rest hour slots against their date's baseline.
func GridStressHourZSQL(slots, baselines string) string {
	return strings.NewReplacer("{{ slots }}", slots, "{{ baselines }}", baselines).
		Replace(macroBody(stripJinjaComments(gridStressHourZMacro)))
}

// GridDayStressSQL renders the day-stress index, flags and badge of every cut
// (date, cut_key, t, final).
func GridDayStressSQL(slots, windows, baselines, p90, cuts string) string {
	return strings.NewReplacer("{{ slots }}", slots, "{{ windows }}", windows, "{{ baselines }}", baselines,
		"{{ p90 }}", p90, "{{ cuts }}", cuts).
		Replace(macroBody(stripJinjaComments(gridDayStressMacro)))
}

// GridStressP90SQL renders the 60-day 90th percentile of completed day-stress
// values (days) for every date in dates.
func GridStressP90SQL(days, dates string) string {
	return strings.NewReplacer("{{ days }}", days, "{{ dates }}", dates).
		Replace(macroBody(stripJinjaComments(gridStressP90Macro)))
}

// GridStressSpineSQL renders the real local hours of every date in dates that
// have ended by now (a SQL timestamptz expression).
func GridStressSpineSQL(dates, tz, now string) string {
	return strings.NewReplacer("{{ dates }}", dates, "{{ tz }}", tz, "{{ now }}", now).
		Replace(macroBody(stripJinjaComments(gridStressSpineMacro)))
}

//go:embed macros/grid_energy_verdict_v1.sql
var gridEnergyVerdictMacro string

// GridEnergyVerdictSQL renders the grid energy verdict (rule 1) of every row of
// dates (date, flags, confidence, pattern) from grid hours (date, local_hour,
// energy_bank, flags). Columns: date, verdict, reason, mode, rest, recovery,
// push, used_days, morning_capacity. A date without a usable morning capacity
// has no row.
func GridEnergyVerdictSQL(hours, dates string) string {
	return strings.NewReplacer("{{ hours }}", hours, "{{ dates }}", dates,
		"{{ energy_calibrated_bands_v2() }}", macroBody(energyCalibrationV2Macro),
		"{{ energy_morning_guidance('bands') }}", EnergyMorningGuidanceSQL("bands")).
		Replace(macroBody(stripJinjaComments(gridEnergyVerdictMacro)))
}

//go:embed macros/grid_night_stress_v1.sql
var gridNightStressMacro string

// GridNightStressSQL renders the night stress (rule 1) of every row of daily
// (date, night_hrv_z, night_rhr_z). Columns: date, night_hrv_z, night_rhr_z,
// night_stress (NULL without either z).
func GridNightStressSQL(daily string) string {
	return strings.ReplaceAll(macroBody(stripJinjaComments(gridNightStressMacro)), "{{ daily }}", daily)
}

//go:embed macros/day_conclusion_v1.sql
var dayConclusionMacro string

//go:embed macros/day_conclusion_kind_v1.sql
var dayConclusionKindMacro string

// DayConclusionSQL renders the day conclusion (rule 1) of every local hour 4..23
// of every row of dates. The inputs are described in the macro.
func DayConclusionSQL(dates, days, hours, workouts string) string {
	kind := func(last, evening, roomSeen string) string {
		return strings.NewReplacer("{{ last }}", last, "{{ evening }}", evening, "{{ room_seen }}", roomSeen).
			Replace(macroBody(stripJinjaComments(dayConclusionKindMacro)))
	}
	return strings.NewReplacer("{{ dates }}", dates, "{{ days }}", days, "{{ hours }}", hours, "{{ workouts }}", workouts,
		`{{ day_conclusion_kind_v1("''::text", "null::text", "false") }}`, kind("''::text", "null::text", "false"),
		`{{ day_conclusion_kind_v1("w.kind", "w.evening", "w.room_seen") }}`, kind("w.kind", "w.evening", "w.room_seen")).
		Replace(macroBody(stripJinjaComments(dayConclusionMacro)))
}

//go:embed macros/norm_shift_v1.sql
var normShiftMacro string

// NormShiftSQL renders the activity norm state (rule 1) of consecutive dates,
// continuing from previous (at most one stored row).
func NormShiftSQL(daily, illness, dates, previous string) string {
	return strings.NewReplacer("{{ daily }}", daily, "{{ illness }}", illness, "{{ dates }}", dates, "{{ previous }}", previous).
		Replace(macroBody(stripJinjaComments(normShiftMacro)))
}

//go:embed macros/day_conclusion_revision_v1.sql
var dayConclusionRevisionMacro string

// DayConclusionRevisionSQL renders how today's conclusion differs from the last
// published one (rule 1): the current row with change and cause.
func DayConclusionRevisionSQL(today, hours, published, nowHour string) string {
	return strings.NewReplacer("{{ today }}", today, "{{ hours }}", hours, "{{ published }}", published, "{{ now_hour }}", nowHour).
		Replace(macroBody(stripJinjaComments(dayConclusionRevisionMacro)))
}

//go:embed macros/day_memory_v1.sql
var dayMemoryMacro string

// DayMemorySQL renders what the server knows about the person for the
// conclusion kind of one day (rule 1) as one JSON object.
func DayMemorySQL(conclusions, checkins, workouts, goal, day, kind, reasons string) string {
	return strings.NewReplacer("{{ conclusions }}", conclusions, "{{ checkins }}", checkins, "{{ workouts }}", workouts,
		"{{ goal }}", goal, "{{ day }}", day, "{{ kind }}", kind, "{{ reasons }}", reasons).
		Replace(macroBody(stripJinjaComments(dayMemoryMacro)))
}

//go:embed macros/device_norm_v1.sql
var deviceNormMacro string

// DeviceNormSQL renders the norm of every usable device night in nights
// (date, channel, source, epoch, value), rule 1.
func DeviceNormSQL(nights string) string {
	return strings.ReplaceAll(macroBody(stripJinjaComments(deviceNormMacro)), "{{ nights }}", nights)
}

//go:embed macros/lead_device_v1.sql
var leadDeviceMacro string

// LeadDeviceSQL renders the leading device of the night and of the day (rule 1)
// for consecutive dates, continuing from previous (at most one row per role).
func LeadDeviceSQL(nights, dates, previous, preferred string) string {
	return strings.NewReplacer("{{ nights }}", nights, "{{ dates }}", dates, "{{ previous }}", previous, "{{ preferred }}", preferred).
		Replace(macroBody(stripJinjaComments(leadDeviceMacro)))
}

//go:embed macros/night_device_pick_v1.sql
var nightDevicePickMacro string

// NightDevicePickSQL renders the nights of every device for the wake dates
// first..last with the one each channel is read from (night_device_pick_v1, rule 3).
func NightDevicePickSQL(nights, leads, first, last string) string {
	return strings.NewReplacer("{{ nights }}", nights, "{{ leads }}", leads, "{{ first }}", first, "{{ last }}", last).
		Replace(macroBody(stripJinjaComments(nightDevicePickMacro)))
}

//go:embed macros/sleep_day_v1.sql
var sleepDayMacro string

// SleepDaySQL renders the sleep of each date first..last by the one device its night is
// read from (sleep_day_v1, rule 3). first, last and tz are SQL text.
func SleepDaySQL(picks, nights, points, sent, first, last, tz string) string {
	return strings.NewReplacer("{{ picks }}", picks, "{{ nights }}", nights, "{{ points }}", points, "{{ sent }}", sent,
		"{{ first }}", first, "{{ last }}", last, "{{ tz }}", tz, "{{ step_instant('p.date') }}", StepInstantSQL("p.date")).
		Replace(macroBody(stripJinjaComments(sleepDayMacro)))
}

//go:embed macros/stage_night_v1.sql
var stageNightMacro string

// StageNightSQL renders the nights of the given device dates by their stages alone
// (stage_night_v1, rule 1). first, last and tz are SQL text.
func StageNightSQL(rows, points, first, last, tz string) string {
	return strings.NewReplacer("{{ rows }}", rows, "{{ points }}", points,
		"{{ first }}", first, "{{ last }}", last, "{{ tz }}", tz, "{{ step_instant('p.date') }}", StepInstantSQL("p.date")).
		Replace(macroBody(stripJinjaComments(stageNightMacro)))
}

//go:embed macros/night_state_v1.sql
var nightStateMacro string

// NightStateSQL renders the usual duration of each night and the time it is over
// (night_state_v1, rule 1). first, last and tz are SQL text.
func NightStateSQL(days, history, points, first, last, tz string) string {
	return strings.NewReplacer("{{ days }}", days, "{{ history }}", history, "{{ points }}", points,
		"{{ first }}", first, "{{ last }}", last, "{{ tz }}", tz, "{{ step_instant('p.date') }}", StepInstantSQL("p.date")).
		Replace(macroBody(stripJinjaComments(nightStateMacro)))
}

//go:embed macros/day_facts_v1.sql
var dayFactsMacro string

// DayFactsSQL renders what stands out at one hour of a day (rule 1). The inputs
// are described in the macro.
func DayFactsSQL(asked, series string) string {
	return strings.NewReplacer("{{ asked }}", asked, "{{ series }}", series).
		Replace(macroBody(stripJinjaComments(dayFactsMacro)))
}
