package storage

import (
	"context"
	"sort"
	"time"
)

// WakeTimeForDate returns the wake-time and sleep-onset hours-of-day (in
// local `loc`) for the night ending on `date` and the night starting on
// `date`, respectively. This is the per-date analogue of
// GetTypicalWakeTime (which averages across N days and is the wrong shape
// for v2.2 stress methodology, see STRESS_MEASUREMENT.md §0 blocker 2).
//
// Algorithm (per STRESS_MEASUREMENT.md §0 blocker 2):
//  1. Pull asleep-state segments (sleep_deep, sleep_rem, sleep_core, sleep_unspecified) for
//     a wide window around date d. sleep_awake is wake, not asleep, and
//     sleep_total is an aggregate that double-counts — neither is loaded.
//  2. Pick the winning source for the period (Apple Watch family >
//     RingConn > anything else by total hours), mirroring the priority
//     used in sri.go / sleepCrossValidationPickExpr.
//  3. Build [start, end] intervals from the winning source, sort, and
//     merge runs with gap ≤ mergeTolerance (default 30min — a brief
//     mid-night arousal does not split the main sleep).
//  4. For wake_time: find the merged run whose MIDPOINT falls within ±6h
//     of the local midnight that starts date d, or, for a run of at least
//     lateNightMin, up to local noon: a sleep from 03:00 to
//     09:30 is the night too. If multiple qualify, pick the longest;
//     tie-break by later-ending end (matches spec "equally-long sleeps
//     split around midnight → pick the one whose end is later").
//     wake_time[d] = end of that run.
//  5. For sleep_onset: same algorithm anchored to local midnight ending
//     date d+1 (i.e. the start of the *next* night). onset = start of
//     that run.
//  6. If either is missing, or by the clock the onset comes 24 h or more after
//     the wake (a night between them was not recorded) → fallback BOTH to default
//     07:00 / 22:00 and set imputed=true. ok=false only on hard DB error or unparseable
//     date input.
//
// Known limitation: a sleep whose midpoint is past local noon (after a
// night shift) is no night here and falls through to imputed=true.
//
// loc must be the tenant's REPORT_TZ. The function does not consult
// REPORT_TZ itself because callers (notably energy_v2_orchestrator) are
// per-tenant and already hold their loc.
func (s *DB) WakeTimeForDate(date string, loc *time.Location) (wakeHour, sleepOnsetHour float64, imputed bool, ok bool) {
	ctx, cancel := queryCtx()
	defer cancel()
	wakeHour, sleepOnsetHour, imputed, ok, _ = s.WakeTimeForDateContext(ctx, date, loc)
	return
}

// WakeTimeForDateContext is the context-aware form used by bounded cache
// maintenance. A database failure is returned separately from missing sleep,
// which retains the existing imputed-window behavior.
func (s *DB) WakeTimeForDateContext(ctx context.Context, date string, loc *time.Location) (wakeHour, sleepOnsetHour float64, imputed bool, ok bool, err error) {
	if loc == nil {
		loc = time.UTC
	}
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return 0, 0, false, false, err
	}
	winStart, winEnd := wakeWindow(d)
	raws, qerr := s.fetchAsleepSegmentsContext(ctx, winStart, winEnd)
	if qerr != nil {
		return 0, 0, false, false, qerr
	}
	preferred, err := readPreferredSleepSource(ctx, s.pool)
	if err != nil {
		return 0, 0, false, false, err
	}
	kinds, err := loadSourceKinds(ctx, s.pool)
	if err != nil {
		return 0, 0, false, false, err
	}
	wakeHour, sleepOnsetHour, imputed = wakeFromSegments(kinds, raws, preferred, d, loc)
	return wakeHour, sleepOnsetHour, imputed, true, nil
}

// wakeWindow is the wide query window: d-1 12:00 local through d+2 12:00
// local. It covers the night ending on d (likely starts d-1 evening) and the
// night starting on d (likely ends d+1 morning), with margin for late risers
// and late sleepers.
func wakeWindow(d time.Time) (time.Time, time.Time) {
	return d.AddDate(0, 0, -1).Add(12 * time.Hour), d.AddDate(0, 0, 2).Add(12 * time.Hour)
}

// wakeFromSegments is the pure selection step shared by the single-date and
// batched resolvers.
func wakeFromSegments(kinds sourceKinds, raws []rawSleepSegment, preferred string, d time.Time, loc *time.Location) (wakeHour, sleepOnsetHour float64, imputed bool) {
	night := sleepPicker(kinds, raws, preferred, pickNight)
	wake, wakeOK := night(d)                    // 00:00 local of date d (start of d)
	onset, onsetOK := night(d.AddDate(0, 0, 1)) // 00:00 local of d+1
	// By the clock, because the pair of hours is all the callers get: on the day
	// of a clock change resolveAwakeBounds would put an onset after 23 h 15 min
	// awake on the date of the wake.
	if !wakeOK || !onsetOK || wallClock(onset.Start, loc).Sub(wallClock(wake.End, loc)) >= 24*time.Hour {
		// imputed_awake_window flag path. Both fields fall back together
		// so downstream consumers don't mix real + fake on the same day.
		return 7.0, 22.0, true
	}
	return hourOfDay(wake.End.In(loc)), hourOfDay(onset.Start.In(loc)), false
}

// mainSleepPicker returns the main sleep within ±midnightWindow of an anchor
// (awakeAt chooses its own anchors).
func mainSleepPicker(kinds sourceKinds, raws []rawSleepSegment, preferred string) func(midnight time.Time) (sleepSegment, bool) {
	return sleepPicker(kinds, raws, preferred, pickMainSleep)
}

// runPicker chooses the sleep of one midnight among merged runs.
type runPicker func(runs []sleepSegment, midnight time.Time) (sleepSegment, bool)

// sleepPicker applies pick to the preferred source when it has a sleep there,
// otherwise to the automatic one.
func sleepPicker(kinds sourceKinds, raws []rawSleepSegment, preferred string, pick runPicker) func(midnight time.Time) (sleepSegment, bool) {
	auto := mergeBySource(kinds, raws)
	var covered, runs []sleepSegment
	if preferred != "" {
		var intervals []sleepSegment
		for _, r := range raws {
			if r.Source == preferred {
				intervals = append(intervals, sleepSegment{Start: r.Start, End: r.End})
			}
		}
		covered = mergeSegments(intervals, 0)
		runs = mergeSegments(covered, mergeTolerance)
	}
	return func(midnight time.Time) (sleepSegment, bool) {
		if selected, valid := preferredMainSleep(runs, covered, midnight, pick); preferred != "" && valid {
			return selected, true
		}
		return pick(auto, midnight)
	}
}

// awakeAt returns nil when the person is known to have woken up on the running date:
// the main sleep has ended and steps were measured since; from noon the end of the
// sleep is enough, or no night on record at all. The marks of the stored hours cannot tell it, because they
// take waking as 07:00 until the next night is known.
func (s *DB) awakeAt(ctx context.Context, date string, at time.Time) (*factsWait, error) {
	day, err := time.ParseInLocation(isoDate, date, at.Location())
	if err != nil {
		return nil, err
	}
	raws, err := s.fetchAsleepSegmentsContext(ctx, day.Add(-12*time.Hour), at)
	if err != nil {
		return nil, err
	}
	preferred, err := readPreferredSleepSource(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	kinds, err := loadSourceKinds(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	// The middle of a late night is past 06:00, out of reach of the window around
	// midnight, so the sleep of the morning is looked at too. The longer one is the
	// night: neither a doze in the morning nor a nap in the evening replaces it.
	mainSleep := mainSleepPicker(kinds, raws, preferred)
	night, ok := mainSleep(day)
	if morning, found := mainSleep(day.Add(midnightWindow)); found && (!ok || morning.Duration() > night.Duration()) {
		night, ok = morning, true
	}
	if !ok {
		if at.Hour() >= 12 {
			return nil, nil
		}
		return waitForHour(at, "no night on record yet"), nil
	}
	if at.Sub(night.End) < mergeTolerance {
		return &factsWait{"the night is not over", night.End.Add(mergeTolerance)}, nil
	}
	if at.Hour() >= 12 {
		return nil, nil
	}
	up := 0
	if end := night.End.In(at.Location()); end.After(day) {
		up = end.Hour()
	}
	var moved bool
	err = s.pool.QueryRow(ctx, `select exists(select 1 from grid_hourly_measured
		where date = $1 and local_hour between $2 and $3 and steps > 0)`, date, up, at.Hour()).Scan(&moved)
	if err != nil || moved {
		return nil, err
	}
	return waitForHour(at, "no steps since the night"), nil
}

// WakeTimes is one resolved day of WakeTimesForDatesContext.
type WakeTimes struct {
	WakeHour, OnsetHour float64
	Imputed             bool
}

// WakeTimesForDatesContext resolves many dates with three statements in total
// (window bounds, one widened segment read, preferred source) instead of two
// reads per date. Results equal WakeTimeForDateContext date by date.
func (s *DB) WakeTimesForDatesContext(ctx context.Context, dates []time.Time, loc *time.Location) ([]WakeTimes, error) {
	if len(dates) == 0 {
		return nil, nil
	}
	if loc == nil {
		loc = time.UTC
	}
	los := make([]time.Time, len(dates))
	his := make([]time.Time, len(dates))
	for i, d := range dates {
		los[i], his[i] = wakeWindow(d)
	}
	// Day-string bounds exactly as the single-date query derives them.
	rows, err := s.pool.Query(ctx, `SELECT TO_CHAR(lo, 'YYYY-MM-DD'), TO_CHAR(hi, 'YYYY-MM-DD')
		FROM unnest($1::timestamptz[], $2::timestamptz[]) WITH ORDINALITY AS w(lo, hi, n) ORDER BY n`, los, his)
	if err != nil {
		return nil, err
	}
	var loDay, hiDay []string
	for rows.Next() {
		var lo, hi string
		if err := rows.Scan(&lo, &hi); err != nil {
			rows.Close()
			return nil, err
		}
		loDay, hiDay = append(loDay, lo), append(hiDay, hi)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	minLo, maxHi := los[0], his[0]
	for i := range los {
		if los[i].Before(minLo) {
			minLo = los[i]
		}
		if his[i].After(maxHi) {
			maxHi = his[i]
		}
	}
	all, err := s.fetchAsleepSegmentsContext(ctx, minLo, maxHi)
	if err != nil {
		return nil, err
	}
	preferred, err := readPreferredSleepSource(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	kinds, err := loadSourceKinds(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	out := make([]WakeTimes, len(dates))
	for i, d := range dates {
		var raws []rawSleepSegment
		for _, r := range all {
			if r.Day < loDay[i] || r.Day > hiDay[i] || !r.End.After(los[i]) || !r.Start.Before(his[i]) {
				continue
			}
			raws = append(raws, r)
		}
		w, o, imputed := wakeFromSegments(kinds, raws, preferred, d, loc)
		out[i] = WakeTimes{WakeHour: w, OnsetHour: o, Imputed: imputed}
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

// midnightWindow is the ±range around local midnight in which a merged
// run's midpoint must fall to be considered "the main sleep" for the
// night ending/starting at that midnight. See spec §0 blocker 2.
const midnightWindow = 6 * time.Hour

// A late night has its midpoint between midnightWindow after midnight and
// local noon. It must last lateNightMin, the shortest night that makes a
// claim (dayFactsMinNight), so a morning nap does not stand in for a night
// that was not recorded.
const lateNightMin = dayFactsMinNight * time.Hour

// wakeWindowRuleVersion is the version of the rule that finds the wake and
// onset of a date. The stored overnight heart rate, sustained load and day
// stress read it, so a change recomputes them from the baseline phase on.
//
// v2: late nights (lateNightMin) and no awake window of 24 h or more.
const wakeWindowRuleVersion = 2

// rawSleepSegment is one row from metric_points — a single sleep-stage
// fragment with its source. We pick the winning source first, then
// merge.
type rawSleepSegment struct {
	Start  time.Time
	End    time.Time
	Source string
	Day    string // SUBSTRING(date,1,10) of the stored point
}

// fetchAsleepSegments queries metric_points for asleep-state fragments
// in [winStart, winEnd] (inclusive of start, exclusive of end), picks
// the winning source by total hours, and returns merged sleepSegments.
func (s *DB) fetchAsleepSegmentsContext(ctx context.Context, winStart, winEnd time.Time) ([]rawSleepSegment, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT date, qty, source
		  FROM metric_points
		 WHERE metric_name IN `+sleepSegmentMetricsSQL+`
		   AND qty > 0
		   AND quality = 'ok'
		   AND SUBSTRING(date, 12, 8) != '00:00:00'
		   AND SUBSTRING(date, 1, 10) >= TO_CHAR($1::timestamptz, 'YYYY-MM-DD')
		   AND SUBSTRING(date, 1, 10) <= TO_CHAR($2::timestamptz, 'YYYY-MM-DD')
		 ORDER BY date ASC, metric_name COLLATE "C", qty`, winStart, winEnd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var raws []rawSleepSegment
	for rows.Next() {
		var dateStr, source string
		var qty float64
		if err := rows.Scan(&dateStr, &qty, &source); err != nil {
			return nil, err
		}
		start, perr := parseSleepDate(dateStr)
		if perr != nil {
			continue
		}
		end := start.Add(time.Duration(qty * float64(time.Hour)))
		if !end.After(winStart) || !start.Before(winEnd) {
			continue
		}
		raws = append(raws, rawSleepSegment{Start: start, End: end, Source: source, Day: dateStr[:10]})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return raws, nil
}

// A short capture or a tolerated gap cannot by itself override an observed
// night. Count covered time in the chosen run separately for each midnight.
func preferredMainSleep(runs, covered []sleepSegment, midnight time.Time, pick runPicker) (sleepSegment, bool) {
	selected, ok := pick(runs, midnight)
	if !ok {
		return sleepSegment{}, false
	}
	var asleep time.Duration
	for _, interval := range covered {
		if !interval.Start.Before(selected.Start) && !interval.End.After(selected.End) {
			asleep += interval.Duration()
		}
	}
	return selected, asleep > time.Hour
}

// mergeBySource picks the winning source (Apple Watch > RingConn >
// highest-total-hours), filters to that source, and merges contiguous /
// overlapping segments.
func mergeBySource(kinds sourceKinds, raws []rawSleepSegment) []sleepSegment {
	if len(raws) == 0 {
		return nil
	}
	totals := map[string]float64{}
	for _, r := range raws {
		totals[r.Source] += r.End.Sub(r.Start).Hours()
	}
	winner := pickWinningSource(kinds, totals)
	if winner == "" {
		return nil
	}
	filtered := make([]sleepSegment, 0, len(raws))
	for _, r := range raws {
		if r.Source != winner {
			continue
		}
		filtered = append(filtered, sleepSegment{Start: r.Start, End: r.End})
	}
	return mergeSegments(filtered, mergeTolerance)
}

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

// pickMainSleep returns the longest merged run whose midpoint is within
// ±midnightWindow of refMidnight.
func pickMainSleep(segs []sleepSegment, refMidnight time.Time) (sleepSegment, bool) {
	return longestRun(segs, func(sg sleepSegment) bool {
		diff := sg.Midpoint().Sub(refMidnight)
		return diff >= -midnightWindow && diff <= midnightWindow
	})
}

// pickNight is pickMainSleep that also takes a late night.
func pickNight(segs []sleepSegment, midnight time.Time) (sleepSegment, bool) {
	noon := time.Date(midnight.Year(), midnight.Month(), midnight.Day(), 12, 0, 0, 0, midnight.Location())
	return longestRun(segs, func(sg sleepSegment) bool {
		diff := sg.Midpoint().Sub(midnight)
		if diff > midnightWindow {
			return !sg.Midpoint().After(noon) && sg.Duration() >= lateNightMin
		}
		return diff >= -midnightWindow
	})
}

// longestRun returns the longest run that qualifies; on a duration tie, the
// later-ending run wins (spec edge case for equal-split nights).
func longestRun(segs []sleepSegment, qualifies func(sleepSegment) bool) (sleepSegment, bool) {
	var best sleepSegment
	var bestDur time.Duration
	found := false
	for _, sg := range segs {
		if !qualifies(sg) {
			continue
		}
		dur := sg.Duration()
		switch {
		case !found:
			best, bestDur, found = sg, dur, true
		case dur > bestDur:
			best, bestDur = sg, dur
		case dur == bestDur && sg.End.After(best.End):
			best = sg
		}
	}
	return best, found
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
