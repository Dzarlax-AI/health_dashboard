package health

import (
	"math"
	"sort"
)

// Shared night observation and its baseline (science audit, stage 4, unit 4.0). One observation per wake
// date and channel ("hr" night heart rate, "hrv" night SDNN), taken from the readiness formula 5 night
// series, and one baseline over the nights D-29..D-7 of the same cohort. Later units move illness, the
// monitor, insight_day and Energy onto it. Nothing here changes a score: the helpers are pure.

// Night channels of a NightObservation.
const (
	NightChannelHR  = "hr"
	NightChannelHRV = "hrv"
)

// Baseline reasons: "" means the baseline is usable.
const (
	NightBaselineNoObservation = "no_observation"
	NightBaselineCohortWarming = "cohort_warming"
	// NightBaselineStale: the cohort has enough baseline nights, but fewer than NightBaselineFreshMinNights of
	// them lie in the fresh part D-20..D-7 (science audit stage 5, baselines F4). The value is still shown;
	// no verdict, z or score term is drawn from the baseline. Reported by Usability, not by Reason (below).
	NightBaselineStale      = "stale"
	NightEstimatorMeanSD    = "mean_sd"
	NightEstimatorMedianMAD = "median_mad"
)

const (
	nightBaselineFirstDay  = 29 // baseline nights are dated D-29 ..
	nightBaselineLastDay   = 7  // .. D-7
	nightBaselineMinNights = readinessNightMinBaseline
	nightMADScale          = 1.4826 // MAD of a normal distribution is sigma / 1.4826
)

// Freshness (science audit stage 5, baselines F4; rule 7, §5a.6 "return after a break"). The fresh part of
// the baseline window is the 14 dates D-20..D-7 (the newest two weeks the baseline may use). A baseline is
// fresh when at least NightBaselineFreshMinNights of its nights are dated there.
//
// Why k = 3: the minimum of 7 nights over the 23 dates D-29..D-7 already implies a density of about 2 nights a
// week, i.e. about 4 nights in 14 dates; k = 3 sits below that, so a user who meets the minimum with evenly
// spread nights (watch off 3-5 nights a week) is never stale. It bites only when the baseline is made of
// nights that are mostly older than two weeks: the return after a break of about two weeks or more, when
// the old baseline no longer describes the person (§5a.6). Three is also the smallest count whose median
// is not a single stray night.
const (
	NightBaselineFreshFirstDay  = 20 // fresh part: D-20 ..
	NightBaselineFreshMinNights = 3  // .. D-7, at least this many baseline nights
)

// Spread floors (S4-3): a baseline spread never drops below these, so a very regular series cannot turn
// a small deviation into a large z. Unit 4.E (the stand on production data) may refine both values.
const (
	NightSpreadFloorHRBpm       = 1.0  // heart rate, bpm, for SD and scaled MAD
	NightSpreadFloorHRVFraction = 0.05 // HRV: a relative spread of 5 %, i.e. ln(1.05) in ln units
)

// HRV is compared on the ln scale (stand 4.E, 2026-12-11: on held-out dates linear SDNN z was right-skewed,
// skew 0.72 and P(z>2) 7.6 %; ln SDNN gave skew 0.04 and 3.8 %). The HRV baseline (Mean, SD, Median, MAD)
// is therefore in ln(ms) units; heart rate stays linear in bpm.
const (
	NightScaleLinear = "linear"
	NightScaleLn     = "ln"
)

// NightScale is the scale on which channel is compared.
func NightScale(channel string) string {
	if channel == NightChannelHRV {
		return NightScaleLn
	}
	return NightScaleLinear
}

// NightObservation is the night value of one channel for a wake date, with its provenance.
type NightObservation struct {
	Date        string
	Channel     string
	Value       float64
	N           int     // samples in the window
	HoursHit    int     // one-hour slots of the window with a sample
	WindowHours float64 // hours of the night window
	Coverage    float64 // HoursHit / window hour slots, 0..1 (0 when unknown)
	Source      string
	Epoch       string
	Method      string
	Quality     string // HRV only: "final" (n >= 4) or "limited" (n = 3)
	Provisional bool   // the night is not yet committed (partial night before the noon commitment)
}

// Cohort is the comparability key of an observation: source, epoch and method.
func (o NightObservation) Cohort() string { return o.Source + " | " + o.Epoch + " | " + o.Method }

// NightBaseline is the baseline of one channel for one wake date, from the nights D-29..D-7 of the cohort
// of the night of D. SD is the population standard deviation (as formula 5), MAD is scaled by 1.4826.
// Both spreads are floored (see NightSpreadFloor*). Mean, SD, Median and MAD are on the channel's Scale:
// ln(ms) for HRV, bpm for heart rate.
type NightBaseline struct {
	Scale  string
	N      int
	Mean   float64
	SD     float64
	Median float64
	MAD    float64
	Cohort string
	Reason string // "", "no_observation" or "cohort_warming"
	// Fresh is the number of baseline nights dated D-20..D-7 (see NightBaselineFreshFirstDay).
	Fresh int

	today float64
}

// WithToday restores the night value of D, on the baseline's scale, into a
// baseline read back from storage, so ZToday works as on a built one.
func (b NightBaseline) WithToday(value float64) NightBaseline {
	if value <= 0 {
		return b
	}
	b.today = value
	if b.Scale == NightScaleLn {
		b.today = math.Log(value)
	}
	return b
}

// BuildNightBaseline builds the baseline of channel for date from obs, the observations of that channel in
// any order (dates outside D-29..D-7 and other cohorts are ignored). The unit is the date: one night per
// wake date (the first observation of a date counts, a repeated date is ignored), so the warm-up minimum,
// N and Fresh count dates, never points. A value <= 0 is not a measurement (baselines F15): it is neither
// the night of D nor a baseline night, on either channel.
func BuildNightBaseline(channel, date string, obs []NightObservation) NightBaseline {
	var today *NightObservation
	for i := range obs {
		if obs[i].Date == date {
			today = &obs[i]
			break
		}
	}
	scale := NightScale(channel)
	if today == nil || today.Value <= 0 {
		return NightBaseline{Scale: scale, Reason: NightBaselineNoObservation}
	}
	tr := func(v float64) float64 {
		if scale == NightScaleLn {
			return math.Log(v)
		}
		return v
	}
	b := NightBaseline{Scale: scale, Cohort: today.Cohort(), today: tr(today.Value)}
	var vals []float64
	seen := map[string]bool{}
	for _, o := range obs {
		age := daysBetweenISO(o.Date, date)
		if age < nightBaselineLastDay || age > nightBaselineFirstDay || o.Cohort() != b.Cohort {
			continue
		}
		if o.Value <= 0 || seen[o.Date] {
			continue
		}
		seen[o.Date] = true
		vals = append(vals, tr(o.Value))
		if age <= NightBaselineFreshFirstDay {
			b.Fresh++
		}
	}
	b.N = len(vals)
	if b.N < nightBaselineMinNights {
		b.Reason = NightBaselineCohortWarming
		return b
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	b.Mean = sum / float64(b.N)
	ss := 0.0
	for _, v := range vals {
		ss += (v - b.Mean) * (v - b.Mean)
	}
	b.SD = math.Sqrt(ss / float64(b.N))
	b.Median = medianOf(vals)
	dev := make([]float64, len(vals))
	for i, v := range vals {
		dev[i] = math.Abs(v - b.Median)
	}
	b.MAD = medianOf(dev) * nightMADScale
	floor := NightSpreadFloorHRBpm
	if scale == NightScaleLn {
		floor = math.Log1p(NightSpreadFloorHRVFraction)
	}
	b.SD, b.MAD = math.Max(b.SD, floor), math.Max(b.MAD, floor)
	return b
}

// Usability is the reason the baseline gives no verdict, with freshness: Reason when it is set, otherwise
// "stale" when fewer than NightBaselineFreshMinNights baseline nights are fresh, otherwise "". Readiness
// formula 7+, insight_day/8 and Energy use it. Reason and ZToday retain their original
// semantics for callers that evaluate freshness separately.
func (b NightBaseline) Usability() string {
	if b.Reason != "" {
		return b.Reason
	}
	if b.Fresh < NightBaselineFreshMinNights {
		return NightBaselineStale
	}
	return ""
}

// ZToday is the z of the night of D against the baseline, on the channel's scale: (today - mean) / SD for "mean_sd" (the estimator
// of formula 5) or (today - median) / MAD for "median_mad". It is nil when the baseline is not usable
// (Reason != "") or the estimator is unknown. A positive z is a value above the baseline.
func (b NightBaseline) ZToday(estimator string) *float64 {
	if b.Reason != "" {
		return nil
	}
	var z float64
	switch estimator {
	case NightEstimatorMeanSD:
		z = (b.today - b.Mean) / b.SD
	case NightEstimatorMedianMAD:
		z = (b.today - b.Median) / b.MAD
	default:
		return nil
	}
	return &z
}

func medianOf(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}
