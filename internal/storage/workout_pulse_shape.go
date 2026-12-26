package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/dayfacts"
)

// workoutPulseWait is how long after its end the note of a workout waits for the
// readings of the pulse. A workout without dense ones gets its note then.
const workoutPulseWait = 30 * time.Minute

// workoutPulseShape reads how the pulse went through one workout, by its public
// id, and when the workout ended. The shape is nil without dense readings.
func (s *DB) workoutPulseShape(ctx context.Context, id string) (*dayfacts.PulseShape, time.Time, error) {
	var row int64
	var start, end time.Time
	// The public id of workout_day_context_v1.
	err := s.pool.QueryRow(ctx, `select id, start_time, end_time from workouts
		where encode(sha256(convert_to(current_schema() || ':' || external_id, 'UTF8')), 'hex') = $1`, id).Scan(&row, &start, &end)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, end, nil
	}
	if err != nil {
		return nil, end, fmt.Errorf("workout pulse shape: %w", err)
	}
	instant := metricInstantSQL("p.date")
	points := "(select $1::bigint as id, " + instant + " as instant, p.qty, p.source from metric_points p" +
		" where p.metric_name = 'heart_rate' and p.quality = 'ok' and " + instant + " >= $2::timestamp and " + instant + " < $3::timestamp + interval '5 minutes')"
	var shape dayfacts.PulseShape
	err = s.pool.QueryRow(ctx, "select calm_start, peak_at, fell from ("+dbtmetrics.WorkoutPulseShapeSQL(
		"(select $1::bigint as id, $2::timestamp as start_time, $3::timestamp as end_time)", points)+") shape",
		row, start.UTC(), end.UTC()).Scan(&shape.CalmStart, &shape.PeakAt, &shape.Fell)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, end, nil
	}
	if err != nil {
		return nil, end, fmt.Errorf("workout pulse shape: %w", err)
	}
	return &shape, end, nil
}
