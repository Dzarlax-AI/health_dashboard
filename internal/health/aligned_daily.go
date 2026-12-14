package health

import (
	"math"
	"time"
)

// Calendar-aligned views of RawMetrics.
//
// The legacy slices (Sleep, Deep, REM, Awake, HRV, RHR, Resp, WristTemp) are
// compacted per metric: each one drops its own missing days. Their index 0 is
// the latest day *that metric* had a value, so Awake[0] and Sleep[0] can be
// different nights, and RHR[0] can be a week old. Sleep analysis, the
// headline and alerts read the series below instead. Index i is always
// LastDate minus i calendar days; nil means no data for that day and 0 is a
// recorded (or structural) zero.
//
// RawMetrics.Daily is the dated source. Inputs without dated rows (unit
// fixtures, probes, replayed captures that only carry the legacy arrays) keep
// the legacy reading: the slices are taken as already contiguous, which is
// the old behaviour for those inputs.

// alignedWindowDays covers the 30-day reader window.
const alignedWindowDays = 30

// calendarDays returns newest-first rows for the n days ending at LastDate.
// A day without a reader row keeps only its Date. ok is false when the input
// has no dated rows.
func calendarDays(d RawMetrics, n int) ([]DailyHealthMetrics, bool) {
	if len(d.Daily) == 0 || d.LastDate == "" {
		return nil, false
	}
	last, err := time.Parse(time.DateOnly, d.LastDate)
	if err != nil {
		return nil, false
	}
	byDate := make(map[string]DailyHealthMetrics, len(d.Daily))
	for _, row := range d.Daily {
		if _, seen := byDate[row.Date]; !seen {
			byDate[row.Date] = row
		}
	}
	out := make([]DailyHealthMetrics, n)
	for i := range out {
		date := last.AddDate(0, 0, -i).Format(time.DateOnly)
		row := byDate[date]
		row.Date = date
		out[i] = row
	}
	return out, true
}

// legacyPointers reads an undated compacted slice as a contiguous series.
func legacyPointers(values []float64, n int) []*float64 {
	out := make([]*float64, min(n, len(values)))
	for i := range out {
		v := values[i]
		out[i] = &v
	}
	return out
}

// alignedMetric returns one metric as a calendar-aligned series of n days.
func alignedMetric(d RawMetrics, n int, legacy []float64, pick func(DailyHealthMetrics) *float64) []*float64 {
	rows, ok := calendarDays(d, n)
	if !ok {
		return legacyPointers(legacy, n)
	}
	out := make([]*float64, n)
	for i, row := range rows {
		if v := pick(row); v != nil && *v > 0 && isFinite(*v) {
			value := *v
			out[i] = &value
		}
	}
	return out
}

// sleepNight is one calendar night of the aligned sleep series.
type sleepNight struct {
	// Index is days before LastDate (0 = the LastDate night).
	Index int
	// Date is the calendar night (YYYY-MM-DD); empty when LastDate is unknown.
	Date                    string
	Sleep, Deep, REM, Awake *float64
}

// daysBefore returns the calendar day n days before day, or "" when day is
// not a valid YYYY-MM-DD.
func daysBefore(day string, n int) string {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, -n).Format(time.DateOnly)
}

// structuralAwakeTolerance is the relative staged-vs-total gap allowed when a
// missing awake value is promoted to a structural zero. It is the same 2%
// rule as ok_awake_structural_zero (recovery_sleep_assessment_v1,
// ComputeSleepEfficiency) and Energy formula 5.
const structuralAwakeTolerance = 0.02

// StructuralZeroAwake returns the awake time of one night. Hourly rollups drop
// sleep_awake rows with qty = 0, so a missing awake row whose deep+rem+core add
// up to the total within 2% is a recorded zero. Any other missing awake value
// stays unknown (nil): wake time was not observed, so it is neither a zero nor
// an average (science audit sleep #4, plan D-13). A recorded value, including
// a recorded 0, is returned as is.
func StructuralZeroAwake(total, deep, rem, core, awake *float64) *float64 {
	nonNegative := func(v *float64) *float64 {
		if v == nil || *v < 0 || !isFinite(*v) {
			return nil
		}
		value := *v
		return &value
	}
	if a := nonNegative(awake); a != nil {
		return a
	}
	if total == nil || *total <= 0 || !isFinite(*total) {
		return nil
	}
	staged := 0.0
	for _, stage := range []*float64{deep, rem, core} {
		if v := nonNegative(stage); v != nil {
			staged += *v
		}
	}
	if staged <= 0 || math.Abs(staged-*total)/(*total) > structuralAwakeTolerance+1e-9 {
		return nil
	}
	zero := 0.0
	return &zero
}

// recordedAwake applies StructuralZeroAwake to one dated night.
func recordedAwake(row DailyHealthMetrics) *float64 {
	return StructuralZeroAwake(row.Sleep, row.Deep, row.REM, row.Core, row.Awake)
}

// alignedSleepSeries returns n newest-first nights. Sleep counts only when
// positive; stage values keep a recorded zero; Awake carries the structural
// zero rule. Legacy undated inputs are read as contiguous slices.
func alignedSleepSeries(d RawMetrics, n int) []sleepNight {
	rows, ok := calendarDays(d, n)
	if !ok {
		sleep := legacyPointers(d.Sleep, n)
		deep, rem, awake := legacyPointers(d.Deep, n), legacyPointers(d.REM, n), legacyPointers(d.Awake, n)
		at := func(values []*float64, i int) *float64 {
			if i < len(values) {
				return values[i]
			}
			return nil
		}
		out := make([]sleepNight, len(sleep))
		for i := range out {
			out[i] = sleepNight{Index: i, Date: daysBefore(d.LastDate, i), Sleep: sleep[i], Deep: at(deep, i), REM: at(rem, i), Awake: at(awake, i)}
		}
		return out
	}
	nonNegative := func(v *float64) *float64 {
		if v == nil || *v < 0 || !isFinite(*v) {
			return nil
		}
		value := *v
		return &value
	}
	out := make([]sleepNight, n)
	for i, row := range rows {
		night := sleepNight{Index: i, Date: row.Date}
		if row.Sleep != nil && *row.Sleep > 0 && isFinite(*row.Sleep) {
			value := *row.Sleep
			night.Sleep = &value
			night.Deep, night.REM = nonNegative(row.Deep), nonNegative(row.REM)
			night.Awake = recordedAwake(row)
		}
		out[i] = night
	}
	return out
}

// recordedNights keeps the aligned nights that have positive sleep.
func recordedNights(nights []sleepNight) []sleepNight {
	out := make([]sleepNight, 0, len(nights))
	for _, night := range nights {
		if night.Sleep != nil && *night.Sleep > 0 {
			out = append(out, night)
		}
	}
	return out
}

// weeklySleepWindow is the calendar span of the weekly sleep summary.
const weeklySleepWindow = 7

// WeeklySleepInputs returns the newest-first arrays read by the weekly sleep
// summary (Go computeSleepAnalysis and the weekly_sleep_analysis macro).
// Index 0 is the LastDate night; nil is no data. All four arrays are empty
// when the reader window has no recorded sleep at all.
func WeeklySleepInputs(d RawMetrics) (sleep, deep, rem, awake []*float64) {
	if len(recordedNights(alignedSleepSeries(d, alignedWindowDays))) == 0 {
		return []*float64{}, []*float64{}, []*float64{}, []*float64{}
	}
	nights := alignedSleepSeries(d, weeklySleepWindow)
	sleep, deep = make([]*float64, len(nights)), make([]*float64, len(nights))
	rem, awake = make([]*float64, len(nights)), make([]*float64, len(nights))
	for i, night := range nights {
		sleep[i], deep[i], rem[i], awake[i] = night.Sleep, night.Deep, night.REM, night.Awake
	}
	return sleep, deep, rem, awake
}

// splitAligned returns the positive values of days [0,7) and [7,n).
func splitAligned(vals []*float64) (recent, baseline []float64) {
	for i, v := range vals {
		if v == nil || *v <= 0 {
			continue
		}
		if i < 7 {
			recent = append(recent, *v)
		} else {
			baseline = append(baseline, *v)
		}
	}
	return recent, baseline
}

// CardTrendSeries keeps gaps at their calendar offsets. A compact display
// value can be older than LastDate and must not become today's observation.
func (d RawMetrics) CardTrendSeries(today string) (steps, rhr, hrv, resp, sleep []*float64) {
	const window = 31
	steps = legacyPointers(d.Steps, window)
	rhr = legacyPointers(d.RHR, window)
	hrv = legacyPointers(d.HRV, window)
	resp = legacyPointers(d.Resp, window)
	metric, vals := d.SleepCardSeries()
	sleep = legacyPointers(vals, window)
	if rows, ok := calendarDays(d, window); ok {
		steps = make([]*float64, window)
		for i, r := range rows {
			if r.Steps != nil && *r.Steps >= 0 && isFinite(*r.Steps) {
				steps[i] = r.Steps
			}
		}
		rhr = alignedMetric(d, window, d.RHR, func(r DailyHealthMetrics) *float64 { return r.RHR })
		hrv = alignedMetric(d, window, d.HRV, func(r DailyHealthMetrics) *float64 { return r.HRV })
		resp = alignedMetric(d, window, d.Resp, func(r DailyHealthMetrics) *float64 { return r.Resp })
		if metric == "sleep_total" {
			sleep = alignedMetric(d, window, d.Sleep, func(r DailyHealthMetrics) *float64 { return r.Sleep })
		}
	}
	// Intraday steps are compared separately through the same local hour.
	if len(d.Daily) > 0 && d.LastDate == today {
		steps = nil
	}
	if metric == "night_sleep_total" && len(d.NightSleepByDate) > 0 {
		sleep = make([]*float64, window)
		for _, s := range d.NightSleepByDate {
			i := daysBetweenISO(s.Date, d.LastDate)
			if i >= 0 && i < window && s.Val > 0 && isFinite(s.Val) && sleep[i] == nil {
				v := s.Val
				sleep[i] = &v
			}
		}
	}
	return
}
