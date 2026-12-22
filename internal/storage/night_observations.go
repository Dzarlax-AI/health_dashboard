package storage

import (
	"context"
	"sort"

	"health-receiver/internal/health"
)

// Shared night observation series (science audit, stage 4, unit 4.0). It reads the readiness formula 5
// night series (readinessNights, the readiness_night_vitals_v1 macro over the live tables) once for a
// date range and serves, per wake date and channel, the observation and its baseline. Illness, the
// monitor, insight_day and Energy will read this instead of their own daily series; 4.0 changes no
// existing consumer.

// NightSeries is the night observations of the wake dates From..To.
type NightSeries struct {
	From, To string
	nights   map[string]*readinessNightRow
	// stored holds the grid rows a reader's series came from: their baselines
	// answer Baseline (StoredNightSeriesContext).
	stored map[string]*storedNight
}

// NightObservation is the shared observation type (see internal/health).
type NightObservation = health.NightObservation

// NightBaseline is the shared baseline type (see internal/health).
type NightBaseline = health.NightBaseline

// NightSeriesContext loads the nights with wake dates from..to (inclusive, 'YYYY-MM-DD') in ONE query.
// A caller that needs the baseline of date D passes from = D-32 (the baseline reads D-29..D-7; the
// macro itself looks 3 days further back for its points).
func (s *DB) NightSeriesContext(ctx context.Context, from, to string) (*NightSeries, error) {
	nights, err := s.readinessNights(ctx, from, to)
	if err != nil {
		return nil, err
	}
	return &NightSeries{From: from, To: to, nights: nights}, nil
}

// Observation returns the night observation of channel ("hr" | "hrv") for the wake date; nil when the
// night or the channel is absent (no night, no eligible value: never a 0).
func (n *NightSeries) Observation(date, channel string) *NightObservation {
	if n == nil {
		return nil
	}
	row := n.nights[date]
	if row == nil {
		return nil
	}
	return row.observation(date, channel)
}

// CohortObservation is Observation by the device (cohort) of o, also on a night another device was read for.
func (n *NightSeries) CohortObservation(date string, o *NightObservation) *NightObservation {
	if n == nil || o == nil {
		return nil
	}
	for _, c := range n.nights[date].observations(date, o.Channel) {
		if c.Cohort() == o.Cohort() {
			return &c
		}
	}
	return nil
}

// Baseline returns the baseline of channel for the wake date: the nights D-29..D-7 of the cohort (source,
// epoch, method) of the night of D, at least 7 of them (see health.BuildNightBaseline). Nights before From
// are not loaded, so a short range gives a warming baseline.
func (n *NightSeries) Baseline(date, channel string) NightBaseline {
	if n == nil {
		return health.BuildNightBaseline(channel, date, nil)
	}
	if r := n.stored[date]; r != nil {
		b := r.hr
		if channel == health.NightChannelHRV {
			b = r.hrv
		}
		if o := n.Observation(date, channel); o != nil {
			b = b.WithToday(o.Value)
		}
		return b
	}
	var obs []NightObservation
	for d, row := range n.nights {
		obs = append(obs, row.observations(d, channel)...)
	}
	// Map order must not leak into the float sums of the baseline: receipt hashes stay deterministic.
	// Stable: the first observation of a date is the one that was picked.
	sort.SliceStable(obs, func(i, j int) bool { return obs[i].Date < obs[j].Date })
	return health.BuildNightBaseline(channel, date, obs)
}

// CohortBaseline is Baseline by the device (cohort) of o, also on a night another device was read for: a
// value of CohortObservation is judged by the nights of its own device.
func (n *NightSeries) CohortBaseline(date, channel string, o *NightObservation) NightBaseline {
	if n == nil || o == nil {
		return n.Baseline(date, channel)
	}
	if picked := n.Observation(date, channel); picked != nil && picked.Cohort() == o.Cohort() {
		return n.Baseline(date, channel)
	}
	var obs []NightObservation
	for d := range n.nights {
		if c := n.CohortObservation(d, o); c != nil {
			obs = append(obs, *c)
		}
	}
	sort.SliceStable(obs, func(i, j int) bool { return obs[i].Date < obs[j].Date })
	return health.BuildNightBaseline(channel, date, obs)
}

// observations is the night of date by every device, the picked one first.
func (r *readinessNightRow) observations(date, channel string) []NightObservation {
	var out []NightObservation
	if o := r.observation(date, channel); o != nil {
		out = append(out, *o)
	}
	if r == nil {
		return out
	}
	for i := range r.Others {
		if r.Others[i].Channel == channel {
			out = append(out, *r.observed(date, channel, &r.Others[i].readinessNightChannel))
		}
	}
	return out
}

func (r *readinessNightRow) observation(date, channel string) *NightObservation {
	if c := r.channel(channel); c != nil {
		return r.observed(date, channel, c)
	}
	return nil
}

func (r *readinessNightRow) observed(date, channel string, c *readinessNightChannel) *NightObservation {
	o := &NightObservation{Date: date, Channel: channel, Value: c.Value, N: c.N, HoursHit: c.HoursHit,
		WindowHours: r.WindowHours, Coverage: c.Coverage, Source: c.Source, Epoch: c.Epoch, Method: c.Method,
		Provisional: r.Provisional}
	if channel == health.NightChannelHRV {
		o.Quality = r.HRVQuality
	}
	return o
}
