package storage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// WakeTimeForDate returns the hour of waking on date and the hour of falling asleep
// that ends it, on the local clock of loc (the tenant's time zone). Both come from
// grid_sleep_days, the one place that decides what a night is; when either night is
// missing, or the two are 24 h or more apart (a night between them was not recorded),
// both are 07:00 / 22:00 and imputed is true. ok is false only on a database error or
// an unreadable date.
func (s *DB) WakeTimeForDate(date string, loc *time.Location) (wakeHour, sleepOnsetHour float64, imputed bool, ok bool) {
	ctx, cancel := queryCtx()
	defer cancel()
	wakeHour, sleepOnsetHour, imputed, ok, _ = s.WakeTimeForDateContext(ctx, date, loc)
	return
}

// WakeTimeForDateContext is the context-aware form used by bounded cache
// maintenance. A database failure is returned separately from missing sleep,
// which gives the imputed window.
func (s *DB) WakeTimeForDateContext(ctx context.Context, date string, loc *time.Location) (wakeHour, sleepOnsetHour float64, imputed bool, ok bool, err error) {
	if loc == nil {
		loc = time.UTC
	}
	d, err := time.ParseInLocation(isoDate, date, loc)
	if err != nil {
		return 0, 0, false, false, err
	}
	days, err := s.WakeTimesForDatesContext(ctx, []time.Time{d}, loc)
	if err != nil {
		return 0, 0, false, false, err
	}
	return days[0].WakeHour, days[0].OnsetHour, days[0].Imputed, true, nil
}

// awakeAt returns nil when the night of the running date is over, by over_at of its
// row in grid_sleep_days (night_state_v1). A date without a row waits for noon.
func (s *DB) awakeAt(ctx context.Context, date string, at time.Time) (*factsWait, error) {
	day, err := time.ParseInLocation(isoDate, date, at.Location())
	if err != nil {
		return nil, err
	}
	var over *time.Time
	err = s.pool.QueryRow(ctx, `select over_at from grid_sleep_days where date = $1`, date).Scan(&over)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("end of the night: %w", err)
	}
	reason := "the night is not over"
	if over == nil {
		noon := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, day.Location())
		over, reason = &noon, "no night on record yet"
	}
	if !at.Before(*over) {
		return nil, nil
	}
	return &factsWait{reason, *over}, nil
}

// WakeTimes is one resolved day of WakeTimesForDatesContext.
type WakeTimes struct {
	WakeHour, OnsetHour float64
	Imputed             bool // one of the two is a default
	WakeKnown           bool // WakeHour is the waking of a recorded night
}

// WakeTimesForDatesContext reads the waking of each date and the falling asleep that
// ends it from grid_sleep_days: the night of the date and the night of the next one.
func (s *DB) WakeTimesForDatesContext(ctx context.Context, dates []time.Time, loc *time.Location) ([]WakeTimes, error) {
	if len(dates) == 0 {
		return nil, nil
	}
	if loc == nil {
		loc = time.UTC
	}
	want := make([]string, 0, 2*len(dates))
	for _, d := range dates {
		want = append(want, d.Format(isoDate), d.AddDate(0, 0, 1).Format(isoDate))
	}
	rows, err := s.pool.Query(ctx, `SELECT date, sleep_at, wake_at FROM grid_sleep_days
		WHERE date = ANY($1::text[]) AND wake_at IS NOT NULL`, want)
	if err != nil {
		return nil, fmt.Errorf("nights: %w", err)
	}
	defer rows.Close()
	nights := map[string]sleepSegment{}
	for rows.Next() {
		var date string
		var n sleepSegment
		if err := rows.Scan(&date, &n.Start, &n.End); err != nil {
			return nil, fmt.Errorf("nights: %w", err)
		}
		nights[date] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("nights: %w", err)
	}
	out := make([]WakeTimes, len(dates))
	for i, d := range dates {
		wake, wakeOK := nights[d.Format(isoDate)]
		onset, onsetOK := nights[d.AddDate(0, 0, 1).Format(isoDate)]
		// By the clock, because the pair of hours is all the callers get: on the day
		// of a clock change resolveAwakeBounds would put an onset after 23 h 15 min
		// awake on the date of the wake.
		if !wakeOK || !onsetOK || wallClock(onset.Start, loc).Sub(wallClock(wake.End, loc)) >= 24*time.Hour {
			// A recorded waking counts at once: the next night is hours away. Only a
			// waking after the default evening leaves no such day.
			out[i] = WakeTimes{WakeHour: 7, OnsetHour: 22, Imputed: true}
			if hour := hourOfDay(wake.End.In(loc)); wakeOK && hour < out[i].OnsetHour {
				out[i].WakeHour, out[i].WakeKnown = hour, true
			}
			continue
		}
		out[i] = WakeTimes{WakeHour: hourOfDay(wake.End.In(loc)), OnsetHour: hourOfDay(onset.Start.In(loc)), WakeKnown: true}
	}
	return out, nil
}

// sleepSegment is a merged asleep-state interval.
type sleepSegment struct {
	Start time.Time
	End   time.Time
}

// Duration of the merged segment.
func (sg sleepSegment) Duration() time.Duration { return sg.End.Sub(sg.Start) }

// Midpoint of the merged segment.
func (sg sleepSegment) Midpoint() time.Time {
	return sg.Start.Add(sg.End.Sub(sg.Start) / 2)
}

// mergeTolerance is the maximum gap between consecutive asleep segments
// that is still considered part of the same main sleep. 30 minutes
// tolerates brief mid-night arousals (toilet, glance at phone) without
// splitting an 8h night into "two short sleeps".
const mergeTolerance = 30 * time.Minute

// wakeWindowRuleVersion is the version of the rule that finds the wake and
// onset of a date. The stored overnight heart rate, sustained load and day
// stress read it, so a change recomputes them from the baseline phase on.
//
// v2: late nights and no awake window of 24 h or more. v3: the nights of
// grid_sleep_days.
const wakeWindowRuleVersion = 3

// pickWinningSource: watch > ring > highest-total, by device kind. The
// 1.0h floor on watch-family avoids picking a wisp of Apple Watch data
// over a real night from another source, mirroring the rule in
// sleepCrossValidationPickExpr (see CLAUDE.md "Sleep Source
// Cross-Validation").
func pickWinningSource(kinds sourceKinds, totals map[string]float64) string {
	return pickSleepSource(kinds, totals, true)
}

// A preference competes only within the current signal class.
func chooseSleepSource(kinds sourceKinds, totals map[string]float64, preferRing bool, preferred string) (source, reason string) {
	if preferred == "" {
		return pickSleepSource(kinds, totals, preferRing), "automatic"
	}
	if totals[preferred] > 1 {
		return preferred, "preferred"
	}
	return pickSleepSource(kinds, totals, preferRing), "preferred_unavailable"
}

// SRI historically gives a ring the ordinary fallback rank. Wake detection,
// its probe, daily wake and sleep architecture give a ring its own rank.
func pickSleepSource(kinds sourceKinds, totals map[string]float64, preferRing bool) string {
	var winner string
	var bestHours float64
	bestRank := 3
	for source, hours := range totals {
		if !(hours > 0) {
			continue
		}
		rank := 2
		if hours > 1 {
			switch kinds.of(source) {
			case "watch":
				rank = 0
			case "ring":
				if preferRing {
					rank = 1
				}
			}
		}
		if rank < bestRank || rank == bestRank && (hours > bestHours || hours == bestHours && source < winner) {
			winner, bestRank, bestHours = source, rank, hours
		}
	}
	return winner
}

// mergeSegments merges sorted-or-unsorted segments where consecutive
// intervals overlap or sit within `tolerance` of each other.
func mergeSegments(segs []sleepSegment, tolerance time.Duration) []sleepSegment {
	if len(segs) == 0 {
		return nil
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].Start.Before(segs[j].Start) })
	out := make([]sleepSegment, 0, len(segs))
	cur := segs[0]
	for i := 1; i < len(segs); i++ {
		nxt := segs[i]
		if nxt.Start.Sub(cur.End) <= tolerance {
			if nxt.End.After(cur.End) {
				cur.End = nxt.End
			}
			continue
		}
		out = append(out, cur)
		cur = nxt
	}
	out = append(out, cur)
	return out
}

// wallClock is what a local clock shows at t, as a UTC time: differences of
// two such times ignore a clock change between them.
func wallClock(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

// hourOfDay returns the local time-of-day as a fractional hour (e.g.
// 07:30 → 7.5). Always in [0, 24).
func hourOfDay(t time.Time) float64 {
	return float64(t.Hour()) + float64(t.Minute())/60.0 + float64(t.Second())/3600.0
}
