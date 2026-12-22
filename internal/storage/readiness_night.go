package storage

import (
	"context"
	"sort"
	"sync"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Readiness formula 5 reads night values: one median heart rate and one median HRV per wake date,
// computed by the readiness_night_vitals_v1 macro (plan 2026-12-08-readiness-v5-night-window.md,
// 3.1-3.4). Go only runs the macro over the live tables in one pass per request and assembles
// the receipt series; no number of the night is computed here.

// readinessNightWindowDays is the receipt series length: the night of D and the 29 before it.
const readinessNightWindowDays = 30

// readinessNightLatestReachDays bounds the display-only "latest night" search into the past.
const readinessNightLatestReachDays = 400

type readinessNightChannel struct {
	Value                         float64
	N                             int
	HoursHit                      int
	Coverage                      float64 // hours_hit / window hour slots (hr_coverage, hrv_coverage of the macro)
	Source, Epoch, Method, Points string
}

type readinessNightRow struct {
	Date        string
	Reason      string
	HR, HRV     *readinessNightChannel
	HRVQuality  string
	WindowHours float64 // window_hours of the macro; 0 when the night has no window
	// Provisional: the wake date's night row is partial, i.e. not yet committed (the morning before the
	// noon commitment; readiness_night_vitals_v1 builds such a night from stage points). Read from
	// completed_night_sleep.capture_completeness, the same field the macro's `provisional` uses.
	Provisional bool
	// Sleep and Others exist only on nights read from grid_device_nights: the hours
	// asleep, and the same night by the devices that were not picked.
	Sleep  *readinessNightChannel `json:",omitempty"`
	Others []readinessNightOther  `json:",omitempty"`
}

const nightColumns = `v.wake_date, coalesce(night_reason,''),
	hr_value, hr_n, hr_hours_hit, hr_source, hr_epoch, hr_method, hr_points_version,
	hrv_value, hrv_n, hrv_hours_hit, hrv_source, hrv_epoch, hrv_method, hrv_points_version, coalesce(hrv_quality,''),
	coalesce(window_hours, 0)::float8, hr_coverage, hrv_coverage,
	coalesce((select bool_or(c.capture_completeness = 'partial') from completed_night_sleep c where c.wake_date = v.wake_date), false)`

var readinessNightsSQL = "select " + nightColumns + " from (" + dbtmetrics.ReadinessNightVitalsLiveSQL("$1::text", "$2::text", "$3::text", "$4::text") + ") v"
var briefingNightsSQL = dbtmetrics.BriefingNightVitalsSQL(nightColumns)

type nightRange struct{ from, to string }
type briefingNightMemoKey struct{}
type briefingNightMemo struct {
	db      *DB
	wide    nightRange
	ranges  []nightRange
	once    sync.Once
	results map[nightRange]map[string]*readinessNightRow
	err     error
}

func withBriefingNightMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, briefingNightMemoKey{}, &briefingNightMemo{})
}

func bindBriefingNightMemo(ctx context.Context, db *DB, date string) {
	memo, _ := ctx.Value(briefingNightMemoKey{}).(*briefingNightMemo)
	if memo == nil {
		return
	}
	memo.db = db
	memo.wide = nightRange{subtractDays(date, DefaultReadinessHistoryDays+readinessHistoryWindowDays), date}
	memo.ranges = []nightRange{
		memo.wide,
		{memo.wide.from, subtractDays(date, 1)},
		{subtractDays(date, readinessNightWindowDays-1), date},
		{subtractDays(date, illnessNightSeriesLookbackDays), date},
	}
}

// load fills every window from one read, so all parts of a briefing see the same nights.
func (m *briefingNightMemo) load(ctx context.Context) error {
	if nights, ok, err := m.db.deviceNights(ctx, m.wide.from, m.wide.to); err != nil || ok {
		m.results = make(map[nightRange]map[string]*readinessNightRow, len(m.ranges))
		for _, window := range m.ranges {
			m.results[window] = nightsBetween(nights, window.from, window.to)
		}
		return err
	}
	from, to := make([]string, len(m.ranges)), make([]string, len(m.ranges))
	m.results = make(map[nightRange]map[string]*readinessNightRow, len(m.ranges))
	for i, window := range m.ranges {
		from[i], to[i] = window.from, window.to
		m.results[window] = make(map[string]*readinessNightRow)
	}
	rows, err := m.db.pool.Query(ctx, briefingNightsSQL, m.wide.from, m.wide.to,
		subtractDays(m.wide.from, 3), addDaysText(m.wide.to, 2), from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var window nightRange
		row, err := scanReadinessNight(rows, &window.from, &window.to)
		if err != nil {
			return err
		}
		m.results[window][row.Date] = row
	}
	return rows.Err()
}

// readinessNights returns the nights with wake dates from..to (inclusive): the stored nights of every device
// with the one each channel is read from, or, where no pass has built them, the owner's nights computed in one
// pass. Dates without a night are absent from the map.
func (s *DB) readinessNights(ctx context.Context, from, to string) (map[string]*readinessNightRow, error) {
	if batch, _ := ctx.Value(gridNightBatchKey{}).(*gridNightBatch); batch != nil && batch.db == s && from >= batch.from && to <= batch.to {
		return batch.window(from, to), nil
	}
	if memo, _ := ctx.Value(briefingNightMemoKey{}).(*briefingNightMemo); memo != nil && memo.db == s {
		for _, window := range memo.ranges {
			if window.from == from && window.to == to {
				memo.once.Do(func() { memo.err = memo.load(ctx) })
				if memo.err != nil {
					return nil, memo.err
				}
				return memo.results[window], nil
			}
		}
	}
	if nights, ok, err := s.deviceNights(ctx, from, to); err != nil || ok {
		return nights, err
	}
	rows, err := s.pool.Query(ctx, readinessNightsSQL, from, to, subtractDays(from, 3), addDaysText(to, 2))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*readinessNightRow{}
	for rows.Next() {
		row, err := scanReadinessNight(rows)
		if err != nil {
			return nil, err
		}
		out[row.Date] = row
	}
	return out, rows.Err()
}

func scanReadinessNight(rows pgx.Rows, prefix ...any) (*readinessNightRow, error) {
	var r readinessNightRow
	var hrV, hrvV, hrCov, hrvCov *float64
	var hrN, hrHit, hrvN, hrvHit *int64
	var hrSrc, hrEpoch, hrMethod, hrPts, hrvSrc, hrvEpoch, hrvMethod, hrvPts *string
	if err := rows.Scan(append(prefix, &r.Date, &r.Reason, &hrV, &hrN, &hrHit, &hrSrc, &hrEpoch, &hrMethod, &hrPts,
		&hrvV, &hrvN, &hrvHit, &hrvSrc, &hrvEpoch, &hrvMethod, &hrvPts, &r.HRVQuality,
		&r.WindowHours, &hrCov, &hrvCov, &r.Provisional)...); err != nil {
		return nil, err
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	num := func(p *int64) int {
		if p == nil {
			return 0
		}
		return int(*p)
	}
	flt := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return *p
	}
	if hrV != nil {
		r.HR = &readinessNightChannel{Value: *hrV, Coverage: flt(hrCov), N: num(hrN), HoursHit: num(hrHit), Source: str(hrSrc), Epoch: str(hrEpoch), Method: str(hrMethod), Points: str(hrPts)}
	}
	if hrvV != nil {
		r.HRV = &readinessNightChannel{Value: *hrvV, Coverage: flt(hrvCov), N: num(hrvN), HoursHit: num(hrvHit), Source: str(hrvSrc), Epoch: str(hrvEpoch), Method: str(hrvMethod), Points: str(hrvPts)}
	}
	return &r, nil
}

func addDaysText(date string, n int) string { return subtractDays(date, -n) }

func (c *readinessNightChannel) value(date string) health.NightValue {
	return health.NightValue{Date: date, Value: c.Value, N: c.N, CoverageH: float64(c.HoursHit),
		Device: c.Source, Epoch: c.Epoch, Method: c.Method, PointsVersion: c.Points}
}

func (c *readinessNightChannel) sameCohort(o *readinessNightChannel) bool {
	return c != nil && o != nil && c.Source == o.Source && c.Epoch == o.Epoch && c.Method == o.Method
}

// nightChannelSeries is the receipt series of one channel for date: the nights D..D-29 of the cohort of
// the night of D, newest first, also those another device led. Without a night of D the channel is absent (empty).
func nightChannelSeries(nights map[string]*readinessNightRow, date, channel string) []health.NightValue {
	out := []health.NightValue{}
	anchor := nights[date].channel(channel)
	if anchor == nil {
		return out
	}
	for i := 0; i < readinessNightWindowDays; i++ {
		d := subtractDays(date, i)
		if c := nights[d].ofCohort(channel, anchor); c != nil {
			out = append(out, c.value(d))
		}
	}
	return out
}

func pickNightHR(r *readinessNightRow) *readinessNightChannel  { return r.HR }
func pickNightHRV(r *readinessNightRow) *readinessNightChannel { return r.HRV }

// nightInputFor fills the formula 5 fields of an input for its date.
func nightInputFor(in readinessScoreInput, nights map[string]*readinessNightRow) readinessScoreInput {
	in.NightMode = true
	in.NightHR = nightChannelSeries(nights, in.Date, health.NightChannelHR)
	in.NightHRV = nightChannelSeries(nights, in.Date, health.NightChannelHRV)
	if r := nights[in.Date]; r != nil && r.HRV != nil {
		in.NightHRVQuality = r.HRVQuality
	}
	if nightsCarrySleep(nights) {
		in.Sleep, in.SleepSource = presentValues(sleepReadinessSeries(nights, in.Date)), ""
		if c := nights[in.Date].channel(nightChannelSleep); c != nil {
			in.SleepSource = c.Source
		}
	}
	return in
}

func latestFrom(nights map[string]*readinessNightRow, asOf string, pick func(*readinessNightRow) *readinessNightChannel) *health.LatestNight {
	dates := make([]string, 0, len(nights))
	for d, r := range nights {
		if d <= asOf && pick(r) != nil {
			dates = append(dates, d)
		}
	}
	if len(dates) == 0 {
		return nil
	}
	sort.Strings(dates)
	d := dates[len(dates)-1]
	c := pick(nights[d])
	return &health.LatestNight{Value: c.Value, Date: d, N: c.N, Source: c.Source}
}

// LatestNightComponents returns the newest eligible night heart rate and HRV not later than asOf, with
// their wake dates (display only, never a 0 or an average). A channel with no eligible night within
// readinessNightLatestReachDays is nil. The bound makes historical reads as-of: no night after asOf is seen.
func (s *DB) LatestNightComponents(ctx context.Context, asOf string) (hr, hrv *health.LatestNight, err error) {
	return s.latestNightComponents(ctx, asOf, nil, "")
}

// latestNightComponents reuses already loaded nights (the range loadedFrom..asOf, may be empty) before
// searching further back.
func (s *DB) latestNightComponents(ctx context.Context, asOf string, loaded map[string]*readinessNightRow, loadedFrom string) (hr, hrv *health.LatestNight, err error) {
	hr, hrv = latestFrom(loaded, asOf, pickNightHR), latestFrom(loaded, asOf, pickNightHRV)
	cursor := asOf
	if loadedFrom != "" {
		cursor = subtractDays(loadedFrom, 1)
	}
	floor := subtractDays(asOf, readinessNightLatestReachDays)
	for hr == nil || hrv == nil {
		var newest *string
		if err := s.pool.QueryRow(ctx, `select max(wake_date) from completed_night_sleep where wake_date <= $1 and wake_date >= $2`, cursor, floor).Scan(&newest); err != nil {
			return nil, nil, err
		}
		if newest == nil {
			break
		}
		from := subtractDays(*newest, 59)
		chunk, err := s.readinessNights(ctx, from, *newest)
		if err != nil {
			return nil, nil, err
		}
		if hr == nil {
			hr = latestFrom(chunk, asOf, pickNightHR)
		}
		if hrv == nil {
			hrv = latestFrom(chunk, asOf, pickNightHRV)
		}
		cursor = subtractDays(from, 1)
	}
	return hr, hrv, nil
}

// attachNightVitals turns data into a night-window input of formula 5: the nights D-29..D, their cohort
// series, the HRV quality and the display-only latest nights. It leaves the day series untouched.
// readinessNightWindowDisabled keeps the formula 4 day-average inputs on the morning readers. It exists for
// the fixtures that pin formula 4 behaviour (day averages, legacy HRV repair markers); production never sets it.
var readinessNightWindowDisabled bool

func (s *DB) attachNightVitals(ctx context.Context, data *health.RawMetrics) error {
	if readinessNightWindowDisabled {
		return nil
	}
	if m := storedMorningFrom(ctx, data.LastDate); m != nil {
		m.applyStoredNight(data)
		return nil
	}
	from := subtractDays(data.LastDate, readinessNightWindowDays-1)
	nights, err := s.readinessNights(ctx, from, data.LastDate)
	if err != nil {
		return err
	}
	in := nightInputFor(readinessScoreInput{Date: data.LastDate}, nights)
	data.NightWindow, data.NightHR, data.NightHRV, data.NightHRVQuality = true, in.NightHR, in.NightHRV, in.NightHRVQuality
	// Energy reads the same nights (S4-2): one load per briefing, the baseline D-29..D-7 lies inside the window.
	ns := &NightSeries{From: from, To: data.LastDate, nights: nights}
	en := health.BuildEnergyNightVitals(ns.Observation(data.LastDate, health.NightChannelHRV), ns.Baseline(data.LastDate, health.NightChannelHRV),
		ns.Observation(data.LastDate, health.NightChannelHR), ns.Baseline(data.LastDate, health.NightChannelHR))
	data.EnergyNight = &en
	if nightsCarrySleep(nights) {
		data.DeviceSleep = &health.DeviceSleepSeries{Source: in.SleepSource, Nights: sleepReadinessSeries(nights, data.LastDate)}
	}
	data.LatestNightHR, data.LatestNightHRV, err = s.latestNightComponents(ctx, data.LastDate, nights, from)
	return err
}
