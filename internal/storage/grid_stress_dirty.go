package storage

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"
)

// Dirty dates of the day-stress layer (grid rule 3). The awake window of date
// D can run past midnight into D+1, so a workout or a step or heart-rate
// sample early on D+1 can change D's day stress. Such an input marks D too, and
// so does a sleep on D+1: its start is the onset of D, the end of that window.
// The phases before the grid need no mark: a repair runs them from weeks before
// the oldest dirty date.

// gridPreviousAwakeDates returns, for every instant, local(instant)-1 when the
// instant lies before the end of the last hour slot of that day's awake window
// (the resolver of stress formula 4). When the window is imputed (no recorded night) or cannot
// be resolved, the rule is "before 06:00 local". Only instants before noon
// local are looked up: no awake window ends later on the next day.
func (s *DB) gridPreviousAwakeDates(ctx context.Context, instants []time.Time, loc *time.Location) []string {
	type candidate struct {
		at  time.Time
		day string // the previous local date
	}
	var cands []candidate
	byDay := map[string]time.Time{}
	for _, at := range instants {
		local := at.In(loc)
		if local.Hour() >= 12 {
			continue
		}
		prev := time.Date(local.Year(), local.Month(), local.Day()-1, 0, 0, 0, 0, loc)
		day := prev.Format(isoDate)
		cands = append(cands, candidate{at: at, day: day})
		byDay[day] = prev
	}
	if len(cands) == 0 {
		return nil
	}
	days := make([]string, 0, len(byDay))
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)
	ends := map[string]time.Time{} // zero: unknown window, use the early-hour rule
	dayTimes := make([]time.Time, len(days))
	for i, d := range days {
		dayTimes[i] = byDay[d]
	}
	if wakes, err := s.WakeTimesForDatesContext(ctx, dayTimes, loc); err != nil || len(wakes) != len(days) {
		if err != nil {
			log.Printf("grid stress dirty dates: awake windows: %v (using the %02d:00 rule)", err, gridStressEarlyHour)
		}
	} else {
		for i, d := range days {
			if wakes[i].Imputed {
				continue
			}
			_, end := resolveAwakeBounds(dayTimes[i], wakes[i].WakeHour, wakes[i].OnsetHour, loc)
			ends[d] = end
		}
	}
	marked := map[string]bool{}
	for _, c := range cands {
		if marked[c.day] {
			continue
		}
		end, ok := ends[c.day]
		if !ok {
			next := byDay[c.day].AddDate(0, 0, 1)
			end = time.Date(next.Year(), next.Month(), next.Day(), gridStressEarlyHour, 0, 0, 0, loc)
		}
		// The last slot of the window runs to the end of its whole UTC hour,
		// and its movement and workout exclusions use the whole slot, so a
		// sample after the window's end but inside that slot still counts.
		if c.at.Before(gridStressSlotEnd(end)) {
			marked[c.day] = true
		}
	}
	out := make([]string, 0, len(marked))
	for d := range marked {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// gridStressSlotEnd is the end of the last hour slot of an awake window that
// ends at end: slots are whole UTC hours (grid_rest_hour_v1).
func gridStressSlotEnd(end time.Time) time.Time {
	t := end.UTC().Truncate(time.Hour)
	if t.Before(end) {
		t = t.Add(time.Hour)
	}
	return t
}

// sleepOnsetEndHour is the local hour from which a sleep belongs to the next
// midnight, not to the last.
const sleepOnsetEndHour = 18

// isSleepSegmentMetric reports the metrics the awake window is read from
// (stage_night_v1).
func isSleepSegmentMetric(metric string) bool {
	switch metric {
	case "sleep_deep", "sleep_rem", "sleep_core", "sleep_unspecified", "sleep_awake":
		return true // time awake is taken out of the sleep, so it moves its ends too
	}
	return false
}

// sleepSegmentMetricsSQL lists the metrics that record time asleep.
const sleepSegmentMetricsSQL = `('sleep_deep','sleep_rem','sleep_core','sleep_unspecified')`

// daysBefore returns the day before each date: the days whose onset the sleep
// of these dates can set.
func daysBefore(dates []string) []string {
	out := make([]string, len(dates))
	for i, d := range dates {
		out[i] = subtractDays(d, 1)
	}
	return out
}

// gridPointSpillDates applies gridPreviousAwakeDates to the step and heart-rate
// points of an ingest batch and adds the day before of its sleep segments,
// whatever their value: a zero removes one. It runs before the ingest transaction and never
// fails the ingest.
func (s *DB) gridPointSpillDates(points []MetricPoint) []string {
	var instants, asleep []time.Time
	for _, p := range points {
		segment := isSleepSegmentMetric(p.MetricName) && !strings.Contains(p.Date, " 00:00:00")
		if !segment && p.MetricName != "step_count" && p.MetricName != "heart_rate" {
			continue
		}
		at, err := parseMetricDate(p.Date)
		if err != nil {
			continue
		}
		if segment {
			asleep = append(asleep, at)
		} else {
			instants = append(instants, at)
		}
	}
	if len(instants) == 0 && len(asleep) == 0 {
		return nil
	}
	ctx, cancel := queryCtx()
	defer cancel()
	loc := s.reportTZLocationContext(ctx)
	var ended []string
	for _, at := range asleep {
		if local := at.In(loc); local.Hour() < sleepOnsetEndHour {
			ended = append(ended, local.Format(isoDate))
		}
	}
	return uniqueStepDates(append(daysBefore(ended), s.gridPreviousAwakeDates(ctx, instants, loc)...))
}

// gridWorkoutDates are the local dates a workout reaches in the day stress:
// local(start) .. local(end + 30 min), plus the day before when the workout
// starts inside that day's awake window.
func (s *DB) gridWorkoutDates(ctx context.Context, start, end time.Time, loc *time.Location) []string {
	tail := end.Add(30 * time.Minute)
	if tail.Before(start) {
		tail = start
	}
	first := start.In(loc).Format(isoDate)
	last := tail.In(loc).Format(isoDate)
	var out []string
	for d := first; d <= last && len(out) < 8; {
		out = append(out, d)
		next, err := addDay(d)
		if err != nil {
			break
		}
		d = next
	}
	return append(out, s.gridPreviousAwakeDates(ctx, []time.Time{start}, loc)...)
}
