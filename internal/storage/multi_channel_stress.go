package storage

import (
	"context"
	"math"
	"slices"
	"sort"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// todayChannelMedian returns the median of `channel`'s samples for the
// observation window of `date` (channelTodayWindow: the local calendar
// day, or for HRV the night ending on `date`, noon D−1 .. noon D). Reuses
// fetchBaselineSamples so the per-channel SQL shapes (per-hour medians of 5-minute
// bucket medians for hr_awake, daily_scores.baseline_hr_overnight for
// hr_overnight, metric_points.qty + overnight-hour filter for hrv, etc.)
// stay in one place and can't drift between the baseline window read and
// the "today" read.
//
// Returns ok=false when there are no samples on `date` or the DB call
// errored — both treated as "no signal", caller skips the flag.
func (s *DB) todayChannelMedian(
	date string,
	channel BaselineChannel,
	loc *time.Location,
) (float64, bool) {
	ctx, cancel := queryCtx()
	defer cancel()
	value, ok, _ := s.todayChannelMedianContext(ctx, date, channel, loc)
	return value, ok
}

func (s *DB) todayChannelMedianContext(ctx context.Context, date string, channel BaselineChannel, loc *time.Location) (float64, bool, error) {
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return 0, false, err
	}
	from, until := channelTodayWindow(channel, d, loc)
	samples, _, err := s.fetchBaselineSamplesContext(ctx, channel, from, until, loc)
	if err != nil {
		return 0, false, err
	}
	if len(samples) == 0 {
		return 0, false, nil
	}
	sort.Float64s(samples)
	return percentileSorted(samples, 0.5), true, nil
}

// channelShift returns `(today − baseline) / sd`, the standard
// "positive means above baseline" z-shift used by temp/resp/rhr in
// §4.3 flag predicates. Returns (0, false) when any prerequisite
// failed — today missing, baseline not usable, sd≤0.
//
// Baselines are fetched fresh per channel; PR-9b accepts the extra DB
// round-trips because the multi-channel flag layer only runs once per
// date and the queries are small (indexed daily-window reads).
func (s *DB) channelShift(
	date string,
	channel BaselineChannel,
	loc *time.Location,
) (float64, bool) {
	ctx, cancel := queryCtx()
	defer cancel()
	value, ok, _ := s.channelShiftContext(ctx, date, channel, loc)
	return value, ok
}

func (s *DB) channelShiftContext(ctx context.Context, date string, channel BaselineChannel, loc *time.Location) (float64, bool, error) {
	bl, ok, err := s.PersonalBaselineContext(ctx, date, channel, 30, loc)
	if err != nil {
		return 0, false, err
	}
	if !ok {
		return 0, false, nil
	}
	today, ok, err := s.todayChannelMedianContext(ctx, date, channel, loc)
	if err != nil {
		return 0, false, err
	}
	if !ok {
		return 0, false, nil
	}
	if bl.MADSD <= 0 {
		return 0, false, nil
	}
	return (today - bl.Median) / bl.MADSD, true, nil
}

// meanFiniteHourZ returns the mean of a per-hour z-slice, skipping
// NaN/±Inf entries. Used as the daily `hr_shift` summary in §4.2 —
// "mean over the awake window of per-hour z-shifts" — fed into
// ParasympatheticRebound. Returns (0, false) when no finite hour is
// present (whole day was a coverage gap).
func meanFiniteHourZ(hourZ []float64) (float64, bool) {
	var sum float64
	var n int
	for _, z := range hourZ {
		if math.IsNaN(z) || math.IsInf(z, 0) {
			continue
		}
		sum += z
		n++
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

// applyStressSignals evaluates the shared daily load and flag predicates after
// resolving each channel's own calibration and coverage. A missing HR series
// still allows the independent overnight signals to fire.
func (s *DB) applyStressSignals(ctx context.Context, date string, loc *time.Location, hourZ []float64, threshold float64, result *SustainedHRLoadResult) error {
	// Pulse and HRV come from the shared night series (S4-1): z_today of the night against the baseline of
	// the same cohort (median/MAD, the estimator these flags always used). One load per call.
	nights, err := s.NightSeriesContext(ctx, subtractDays(date, nightSeriesLookbackDays), date)
	if err != nil {
		return err
	}
	rhrShift, rhrOK, hrvDrop, hrvOK := nightStressShifts(nights, date)
	tempZ, tempOK, err := s.channelShiftContext(ctx, date, ChannelTemp, loc)
	if err != nil {
		return err
	}
	respZ, respOK, err := s.channelShiftContext(ctx, date, ChannelResp, loc)
	if err != nil {
		return err
	}
	dayHRShift, dayHROK := meanFiniteHourZ(hourZ)

	inputs := &stressSignalInputs{hourZ: hourZ, threshold: threshold, temp: availableStressShift(tempZ, tempOK),
		resp: availableStressShift(respZ, respOK), drop: availableStressShift(hrvDrop, hrvOK),
		rhr: availableStressShift(rhrShift, rhrOK), dayHR: availableStressShift(dayHRShift, dayHROK)}
	var signals []string
	var load *float64 // NULL: no hourly series, the load was not measured
	err = s.pool.QueryRow(ctx, dbtmetrics.BriefingStressSignalsSQL(), inputs.hourZ, inputs.threshold,
		inputs.temp, inputs.resp, inputs.drop, inputs.rhr, inputs.dayHR).Scan(&load, &signals)
	if err != nil {
		return err
	}
	if load != nil {
		result.SustainedHRLoadZ = *load
	} else {
		result.loadUnmeasured = true
	}
	result.signalInputs = inputs
	result.Flags = append(result.Flags, currentStressFlags(signals)...)
	return nil
}

// nightSeriesLookbackDays is the From offset of a NightSeries that serves the baseline of one date.
const nightSeriesLookbackDays = 32

// nightStressShifts are the rhr_shift (night pulse above its baseline) and hrv_drop (night HRV below its
// baseline, positive = below) inputs of the stress flags for date, with availability. No night, a warming
// cohort baseline, or a provisional pulse night under the coverage minimum (nightHRTooShort) leaves the
// input unavailable: the flag cannot fire on it, and nothing is substituted (S4-6, S4-8).
//
// hrv_drop is not made stricter here for a limited HRV night (n = 3): the flag predicates in
// briefing_stress_signals combine it with another channel (illness_signature needs temp and resp,
// recovery_debt needs rhr), so it never fires on its own.
func nightStressShifts(nights *NightSeries, date string) (rhr float64, rhrOK bool, hrvDrop float64, hrvOK bool) {
	if obs := nights.Observation(date, health.NightChannelHR); obs != nil && !nightHRTooShort(obs) {
		if z := nights.Baseline(date, health.NightChannelHR).ZToday(health.NightEstimatorMedianMAD); z != nil {
			rhr, rhrOK = *z, true
		}
	}
	if obs := nights.Observation(date, health.NightChannelHRV); obs != nil {
		if z := nights.Baseline(date, health.NightChannelHRV).ZToday(health.NightEstimatorMedianMAD); z != nil {
			hrvDrop, hrvOK = -*z, true
		}
	}
	return
}

func availableStressShift(value float64, available bool) *float64 {
	if !available {
		return nil
	}
	return &value
}

// currentStressFlags excludes retired interpretations from new decisions.
// Never mutate the flags shared with a snapshot or an archived receipt.
func currentStressFlags(flags []string) []string {
	const retired = "parasympathetic_rebound"
	if !slices.Contains(flags, retired) {
		return flags
	}
	return slices.DeleteFunc(slices.Clone(flags), func(flag string) bool { return flag == retired })
}
