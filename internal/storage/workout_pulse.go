package storage

import (
	"context"
	"fmt"
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// workoutPulseDays is how far back a repair looks for workouts that still
// need a pulse: the watch's readings can reach the server after the workout.
const workoutPulseDays = 14

type pulseExecer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// fillWorkoutPulse gives the workouts in scope (a condition on w) that carry
// no pulse of their own the average the watch measured meanwhile
// (workout_pulse_v1), and takes back a borrowed one that no longer holds.
// workouts.pulse_source names the device of a borrowed pulse and is NULL when
// the workout reported it itself; a reported pulse is never touched.
func fillWorkoutPulse(ctx context.Context, q pulseExecer, scope string, args ...any) error {
	sessions := "(select w.id, w.start_time, w.end_time from workouts w where w.end_time > w.start_time" +
		" and (w.avg_hr_bpm is null or w.pulse_source is not null) and " + scope + ")"
	instant := metricInstantSQL("p.date")
	points := "(select s.id, " + instant + " as instant, p.qty, p.source from " + sessions + " s join metric_points p" +
		" on p.metric_name = 'heart_rate' and p.quality = 'ok'" +
		" and " + instant + " between (s.start_time at time zone 'UTC') and (s.end_time at time zone 'UTC'))"
	if _, err := q.Exec(ctx, "with pulse as materialized ("+dbtmetrics.WorkoutPulseSQL(sessions, points)+
		") update workouts t set avg_hr_bpm = p.pulse, pulse_source = p.source from "+sessions+
		" s left join pulse p on p.id = s.id where t.id = s.id"+
		// Checked on the row itself too: a writer that commits while this update
		// waits for the row must not lose the pulse or the times it wrote.
		" and (t.avg_hr_bpm is null or t.pulse_source is not null) and (t.start_time, t.end_time) = (s.start_time, s.end_time)"+
		" and (t.avg_hr_bpm, t.pulse_source) is distinct from (p.pulse, p.source)", args...); err != nil {
		return fmt.Errorf("fill workout pulse: %w", err)
	}
	return nil
}

// fillRecentWorkoutPulse repeats the fill for the last days up to today. It
// takes the cache journal row first, as every writer of workouts does (an XML
// import is another process, which cacheMu does not hold back).
func fillRecentWorkoutPulse(ctx context.Context, tx pgx.Tx, today string) error {
	if _, err := lockCacheMaintenanceRow(ctx, tx); err != nil {
		return err
	}
	return fillWorkoutPulse(ctx, tx, "w.end_time >= $1::date::timestamptz", subtractDays(today, workoutPulseDays))
}

// addWorkoutSources adds the recording device to the cards a person sees. It
// runs on the feed only: a device name never enters the facts of the AI note.
func (s *DB) addWorkoutSources(ctx context.Context, cards []health.WorkoutCard, language int) error {
	ids := make([]string, len(cards))
	for i, card := range cards {
		ids[i] = card.ID
	}
	// The public id of workout_day_context_v1.
	rows, err := s.pool.Query(ctx, `select id, source_name, pulse_source from (
			select encode(sha256(convert_to(current_schema() || ':' || external_id, 'UTF8')), 'hex') as id,
			       coalesce(source_name, '') as source_name, coalesce(pulse_source, '') as pulse_source
			from workouts where source_name is not null or pulse_source is not null) w
		where id = any($1)`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	extra := map[string][]health.WorkoutMetric{}
	for rows.Next() {
		var id, source, pulse string
		if err := rows.Scan(&id, &source, &pulse); err != nil {
			return err
		}
		if source != "" {
			extra[id] = append(extra[id], health.WorkoutMetric{Label: [3]string{"Source", "Источник", "Izvor"}[language], Value: source})
		}
		if pulse != "" && pulse != source {
			extra[id] = append(extra[id], health.WorkoutMetric{Label: [3]string{"HR source", "Источник пульса", "Izvor pulsa"}[language], Value: pulse})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range cards {
		if more := extra[cards[i].ID]; len(more) > 0 {
			cards[i].Metrics = append(append([]health.WorkoutMetric{}, cards[i].Metrics...), more...)
		}
	}
	return nil
}

// cleanSourceName keeps a device name printable and short.
func cleanSourceName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, name))
	if runes := []rune(name); len(runes) > 128 {
		name = string(runes[:128])
	}
	return name
}
