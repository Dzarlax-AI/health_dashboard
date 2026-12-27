package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/health"
)

// gridNightsRuleVersion identifies how grid_daily_nights rows are built: the
// night observations of readiness_night_vitals_v1 and their baselines
// (health.BuildNightBaseline), the observed-night points of the breathing rate,
// SpO2 and wrist temperature, the sleep hours the sleep tile shows (the whole day,
// naps included; the night alone is grid_sleep_days.night_hours) and, for the
// unsettled dates, the recorded episode with its sleep phase fact. Version 2
// reads the points over the joined main sleep session (nightWindowObservedPointsSQL).
// Version 3 takes SpO2 from one device a night and reads the night of an owner
// whose episodes the app did not send from its stages.
const gridNightsRuleVersion = 3

// gridNightsIdentityText is the monitor part of the grid phase identity. Rules
// 1 to 8 had none and keep their exact text.
func gridNightsIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 9 {
		return ""
	}
	return fmt.Sprintf("\nnights=%d", gridNightsRuleVersion)
}

// gridNightBaselineDays is how many nights before a date its baseline reads
// (health.BuildNightBaseline: D-29..D-7).
const gridNightBaselineDays = 29

// storedSleepPhase is the sleep phase fact of one night with the episode it was
// evaluated for; ID is empty when the macro gave no fact for that episode.
type storedSleepPhase struct {
	Episode   *health.MorningSleepEpisode `json:"episode"`
	ID        string                      `json:"id,omitempty"`
	Statement string                      `json:"statement,omitempty"`
	Gap       *float64                    `json:"gap,omitempty"`
}

// sleepEpisodeKey names the night version a stored episode and phase fact
// belong to: a reader that sees another version of the night computes instead.
func sleepEpisodeKey(wakeDate, inputHash, source, capture, finalization string, hours float64) string {
	b, _ := json.Marshal([]any{wakeDate, inputHash, source, capture, finalization, hours})
	return string(b)
}

func completedNightKey(n health.CompletedNightSleep) string {
	return sleepEpisodeKey(n.WakeDate, n.InputHash, n.Source, n.CaptureCompleteness, n.FinalizationState, n.DurationHours)
}

// rebuildGridNights replaces the grid_daily_nights rows of from..last. Nights,
// points and sleep hours are read once for the whole range; every value belongs
// to one wake date, so it equals the read of its own date. The night baselines
// read the same live night series as the readiness row of the date, so the
// monitor and readiness judge one baseline.
func (s *DB) rebuildGridNights(ctx context.Context, from, last, today string) error {
	nights, err := s.NightSeriesContext(ctx, subtractDays(from, gridNightBaselineDays), last)
	if err != nil {
		return fmt.Errorf("grid nights: %w", err)
	}
	points, err := s.NightWindowObservedMetricPoints(ctx, from, last, InsightNightRespiratoryRate, InsightNightSpO2, WristTemperatureMetric)
	if err != nil {
		return fmt.Errorf("grid night points: %w", err)
	}
	values := map[string]map[string][]float64{}
	for _, p := range points {
		if values[p.WakeDate] == nil {
			values[p.WakeDate] = map[string][]float64{}
		}
		values[p.WakeDate][p.Metric] = append(values[p.WakeDate][p.Metric], p.Value)
	}
	sleep, err := s.chartReader(ctx).metricObservations("sleep_total", from, last+" 23:59:59", "day", CurrentMetricAggregation("sleep_total", ""), false)
	if err != nil {
		return fmt.Errorf("grid night sleep hours: %w", err)
	}
	if sleep, err = s.withSleepDays(ctx, "sleep_total", from, last, sleep); err != nil {
		return fmt.Errorf("grid night sleep hours: %w", err)
	}
	hours := map[string]*float64{}
	for i := range sleep {
		if len(sleep[i].Date) >= len(isoDate) {
			hours[sleep[i].Date[:len(isoDate)]] = &sleep[i].Qty
		}
	}
	nonNil := func(v []float64) []float64 {
		if v == nil {
			return []float64{}
		}
		return v
	}
	cutoff := subtractDays(today, gridSettledDays)
	for d := from; d <= last; {
		if err := ctx.Err(); err != nil {
			return err
		}
		var night any
		if row := nights.nights[d]; row != nil {
			b, err := json.Marshal(row)
			if err != nil {
				return err
			}
			night = json.RawMessage(b)
		}
		window := &NightSeries{From: subtractDays(d, gridNightBaselineDays), To: d, nights: map[string]*readinessNightRow{}}
		for i := 0; i <= gridNightBaselineDays; i++ {
			wake := subtractDays(d, i)
			if row := nights.nights[wake]; row != nil {
				window.nights[wake] = row
			}
		}
		hr, err := json.Marshal(window.Baseline(d, health.NightChannelHR))
		if err != nil {
			return err
		}
		hrv, err := json.Marshal(window.Baseline(d, health.NightChannelHRV))
		if err != nil {
			return err
		}
		var key, status *string
		var episode, phase any
		if d >= cutoff {
			if key, status, episode, phase, err = s.gridNightEpisode(ctx, d); err != nil {
				return fmt.Errorf("grid night episode %s: %w", d, err)
			}
		}
		v := values[d]
		if _, err := s.pool.Exec(ctx, `insert into grid_daily_nights (date, night, hr_baseline, hrv_baseline,
			resp_points, spo2_points, wrist_points, sleep_hours, episode_key, episode, episode_status, sleep_phase,
			rule_version, provisional, computed_at) values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,now())`,
			d, night, json.RawMessage(hr), json.RawMessage(hrv), nonNil(v[InsightNightRespiratoryRate]), nonNil(v[InsightNightSpO2]),
			nonNil(v[WristTemperatureMetric]), hours[d], key, episode, status, phase, gridNightsRuleVersion, d >= today); err != nil {
			return fmt.Errorf("grid nights %s: %w", d, err)
		}
		next, err := addDay(d)
		if err != nil {
			return err
		}
		d = next
	}
	return nil
}

// gridNightEpisode evaluates the recorded episode of the night of date and, for
// a usable final night, its sleep phase fact, as the Today read would.
func (s *DB) gridNightEpisode(ctx context.Context, date string) (key, status *string, episode, phase any, err error) {
	sleep, night, err := s.morningReportNight(ctx, date, date)
	if err != nil || night == nil {
		return nil, nil, nil, nil, err
	}
	e, st, err := s.computeMorningSleepEpisode(ctx, *night)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	k := completedNightKey(*night)
	if e != nil {
		b, err := json.Marshal(e)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		episode = json.RawMessage(b)
	}
	if sleep.HasUsableFinalNight(date) {
		sleep.Episode = e
		if e == nil {
			// The Today read falls back to the source's own stage totals when
			// they agree with the night (health.RecordedSleepAggregate).
			sources, err := s.sleepSourcesOnDate(ctx, date)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			h := night.DurationHours
			sleep.Episode = health.RecordedSleepAggregate(&health.BriefingResponse{Date: date,
				Sleep: &health.SleepAnalysis{LatestDate: date, LatestTotal: &h, Sources: sources}}, date, night.Source, h)
		}
		if sleep.Episode != nil {
			p, err := s.computeSleepPhase(ctx, sleep, s.reportTZLocationContext(ctx))
			if err != nil {
				return nil, nil, nil, nil, err
			}
			b, err := json.Marshal(p)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			phase = json.RawMessage(b)
		}
	}
	return &k, &st, episode, phase, nil
}

// storedNight is one grid_daily_nights row.
type storedNight struct {
	night                        *readinessNightRow
	hr, hrv                      health.NightBaseline
	respiratory, oxygen, wristTC []float64
}

// gridNightsStale reports whether nights of from..to changed since the pass
// wrote their rows, so a reader computes instead of serving them:
//   - a settled date of the range, or one whose samples its nights read, got
//     late data (grid_pending_settled: the pass does not rewrite those rows);
//   - an unsettled night arrived or changed after the pass, which names the
//     night version it read in episode_key. Finalization alone changes no
//     stored night value and does not count.
func (s *DB) gridNightsStale(ctx context.Context, from, to string) (bool, error) {
	var late bool
	if err := s.pool.QueryRow(ctx, `select exists (select 1 from grid_pending_settled where layer='grid' and date between $1 and $2)`,
		subtractDays(from, gridNightSpilloverDays), to).Scan(&late); err != nil || late {
		return late, err
	}
	rows, err := s.pool.Query(ctx, `select n.wake_date, n.input_hash, n.source, n.capture_completeness, n.duration_hours, g.episode_key
		from `+leadNightsSQL("$1::text", "$2::text")+` n left join grid_daily_nights g on g.date = n.wake_date`, max(from, subtractDays(s.TodayContext(ctx), gridSettledDays)), to)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var date, hash, source, capture string
		var hours float64
		var key *string
		if err := rows.Scan(&date, &hash, &source, &capture, &hours, &key); err != nil {
			return false, err
		}
		var stored []any
		if key == nil || json.Unmarshal([]byte(*key), &stored) != nil || len(stored) != 6 ||
			stored[0] != date || stored[1] != hash || stored[2] != source || stored[3] != capture || stored[5] != hours {
			return true, nil
		}
	}
	return false, rows.Err()
}

// storedNightRange reads the rows of from..to. ok is false, and the caller
// computes, when the pass has not covered the range: a date without a row
// (dates before the first stored one need none if no night precedes it), a
// past date whose row is still provisional, or a night that changed since
// (gridNightsStale).
func (s *DB) storedNightRange(ctx context.Context, from, to string) (map[string]*storedNight, bool, error) {
	var first, firstNight *string
	if err := s.pool.QueryRow(ctx, `select (select min(date) from grid_daily_nights), (select min(wake_date) from completed_night_sleep)`).Scan(&first, &firstNight); err != nil {
		return nil, false, err
	}
	if first == nil || *first > to {
		return nil, false, nil
	}
	lo := from
	if *first > lo {
		if firstNight != nil && *firstNight < *first {
			return nil, false, nil
		}
		lo = *first
	}
	if stale, err := s.gridNightsStale(ctx, from, to); err != nil || stale {
		return nil, false, err
	}
	today := s.TodayContext(ctx)
	rows, err := s.pool.Query(ctx, `select date, night, hr_baseline, hrv_baseline, resp_points, spo2_points, wrist_points, provisional
		from grid_daily_nights where date between $1 and $2 order by date`, lo, to)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := map[string]*storedNight{}
	for rows.Next() {
		var d string
		var night, hr, hrv []byte
		var provisional bool
		n := &storedNight{}
		if err := rows.Scan(&d, &night, &hr, &hrv, &n.respiratory, &n.oxygen, &n.wristTC, &provisional); err != nil {
			return nil, false, err
		}
		if provisional && d < today {
			return nil, false, nil
		}
		if len(night) > 0 {
			n.night = &readinessNightRow{}
			if err := json.Unmarshal(night, n.night); err != nil {
				return nil, false, fmt.Errorf("stored night %s: %w", d, err)
			}
		}
		if err := errors.Join(json.Unmarshal(hr, &n.hr), json.Unmarshal(hrv, &n.hrv)); err != nil {
			return nil, false, fmt.Errorf("stored night baseline %s: %w", d, err)
		}
		out[d] = n
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return out, len(out) == daysBetween(lo, to), nil
}

// storedNightSeries is the stored rows as a night series whose baselines are
// the stored ones.
func storedNightSeries(from, to string, rows map[string]*storedNight) *NightSeries {
	out := &NightSeries{From: from, To: to, nights: map[string]*readinessNightRow{}, stored: rows}
	for d, n := range rows {
		if n.night != nil {
			out.nights[d] = n.night
		}
	}
	return out
}

// StoredNightSeriesContext is NightSeriesContext for readers: the rows the grid
// pass stored (grid_daily_nights), or the live computation for a range the pass
// has not covered.
func (s *DB) StoredNightSeriesContext(ctx context.Context, from, to string) (*NightSeries, error) {
	rows, ok, err := s.storedNightRange(ctx, from, to)
	if err != nil {
		return nil, err
	}
	if ok {
		return storedNightSeries(from, to, rows), nil
	}
	return s.NightSeriesContext(ctx, from, to)
}

// storedNightPoints is NightWindowObservedMetricPoints over the stored rows of
// from..to for the monitor's three metrics, in the same order.
func storedNightPoints(rows map[string]*storedNight, from, to string) ([]NightMetricPoint, error) {
	var out []NightMetricPoint
	for d := from; d <= to; {
		if n := rows[d]; n != nil {
			for _, m := range []struct {
				metric string
				values []float64
			}{{InsightNightSpO2, n.oxygen}, {InsightNightRespiratoryRate, n.respiratory}, {WristTemperatureMetric, n.wristTC}} {
				for _, v := range m.values {
					out = append(out, NightMetricPoint{WakeDate: d, Metric: m.metric, Value: v})
				}
			}
		}
		next, err := addDay(d)
		if err != nil {
			return nil, err
		}
		d = next
	}
	return out, nil
}

// storedEpisode is the stored recorded episode of one night version.
type storedEpisode struct {
	episode *health.MorningSleepEpisode
	status  string
	phase   *storedSleepPhase
}

// readStoredEpisode returns the stored episode of the night version key, or nil
// when the pass has not evaluated that version.
func (s *DB) readStoredEpisode(ctx context.Context, date, key string) (*storedEpisode, error) {
	var status *string
	var episode, phase []byte
	err := s.pool.QueryRow(ctx, `select episode, episode_status, sleep_phase from grid_daily_nights where date=$1 and episode_key=$2`, date, key).Scan(&episode, &status, &phase)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := &storedEpisode{}
	if status != nil {
		out.status = *status
	}
	if len(episode) > 0 {
		out.episode = &health.MorningSleepEpisode{}
		if err := json.Unmarshal(episode, out.episode); err != nil {
			return nil, err
		}
		loc := s.reportTZLocationContext(ctx)
		for _, t := range []*time.Time{out.episode.Start, out.episode.Wake} {
			if t != nil {
				*t = t.In(loc)
			}
		}
	}
	if len(phase) > 0 {
		out.phase = &storedSleepPhase{}
		if err := json.Unmarshal(phase, out.phase); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// StoredLatestSleepNight is the newest date with sleep hours as the grid pass
// stored it. ok is false, and the caller reads the series, unless the pass has
// written every date from that night to today and no night of them changed
// since: otherwise a newer night could exist without its row.
func (s *DB) StoredLatestSleepNight(ctx context.Context) (hours float64, date string, ok bool, err error) {
	today := s.TodayContext(ctx)
	var written int
	err = s.pool.QueryRow(ctx, `select n.date, n.sleep_hours,
			(select count(*) from grid_daily_nights g where g.date between n.date and $1 and (g.date = $1 or not g.provisional))
		from grid_daily_nights n where n.sleep_hours is not null and n.date <= $1 order by n.date desc limit 1`, today).Scan(&date, &hours, &written)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil || written != daysBetween(date, today) {
		return 0, "", false, err
	}
	stale, err := s.gridNightsStale(ctx, date, today)
	if err != nil || stale {
		return 0, "", false, err
	}
	return hours, date, true, nil
}
