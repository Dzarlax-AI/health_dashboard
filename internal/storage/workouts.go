package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

// Workout is the persisted summary of one Apple Health workout. Pointer
// fields are NULL-able in the DB — they are absent from the source payload
// either because the activity does not produce that signal (e.g. distance
// for indoor strength training) or because the user has not configured the
// HR zones env var (HR-zone columns).
type Workout struct {
	ExternalID  string    `json:"external_id"`
	Name        string    `json:"name"`
	StartTime   time.Time `json:"start_time"`
	EndTime     time.Time `json:"end_time"`
	DurationSec float64   `json:"duration_sec"`
	IsIndoor    bool      `json:"is_indoor"`
	Location    string    `json:"location,omitempty"`
	// SourceName is the app or device that recorded the workout. It is written
	// on ingest; a sender that omits it keeps the stored one.
	SourceName string `json:"-"`

	AvgHRBPM   *float64 `json:"avg_hr_bpm,omitempty"`
	MaxHRBPM   *float64 `json:"max_hr_bpm,omitempty"`
	EnergyKcal *float64 `json:"energy_kcal,omitempty"`
	Intensity  *float64 `json:"intensity,omitempty"`

	DistanceKm     *float64 `json:"distance_km,omitempty"`
	AvgSpeedKmh    *float64 `json:"avg_speed_kmh,omitempty"`
	MaxSpeedKmh    *float64 `json:"max_speed_kmh,omitempty"`
	ElevationUpM   *float64 `json:"elevation_up_m,omitempty"`
	StepCountTotal *int     `json:"step_count_total,omitempty"`
	StepCadenceSpm *float64 `json:"step_cadence_spm,omitempty"`

	TemperatureC *float64 `json:"temperature_c,omitempty"`
	HumidityPct  *float64 `json:"humidity_pct,omitempty"`

	HRZ1Sec *int `json:"hr_z1_sec,omitempty"`
	HRZ2Sec *int `json:"hr_z2_sec,omitempty"`
	HRZ3Sec *int `json:"hr_z3_sec,omitempty"`
	HRZ4Sec *int `json:"hr_z4_sec,omitempty"`
	HRZ5Sec *int `json:"hr_z5_sec,omitempty"`
}

// WorkoutTypeCount is one row of ListWorkoutTypes — how many workouts of a
// given name are stored, plus the date range. Used by the discovery tool
// that lets Claude find the exact name string before filtering.
type WorkoutTypeCount struct {
	Name      string    `json:"name"`
	Count     int       `json:"count"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// WorkoutStats is the rollup returned by WorkoutStats.
type WorkoutStats struct {
	Count            int      `json:"count"`
	TotalDurationSec float64  `json:"total_duration_sec"`
	TotalDistanceKm  *float64 `json:"total_distance_km,omitempty"`
	TotalEnergyKcal  *float64 `json:"total_energy_kcal,omitempty"`
	AvgHRBPM         *float64 `json:"avg_hr_bpm,omitempty"`
	MaxHRBPM         *float64 `json:"max_hr_bpm,omitempty"`
	TotalZ1Sec       *int     `json:"total_hr_z1_sec,omitempty"`
	TotalZ2Sec       *int     `json:"total_hr_z2_sec,omitempty"`
	TotalZ3Sec       *int     `json:"total_hr_z3_sec,omitempty"`
	TotalZ4Sec       *int     `json:"total_hr_z4_sec,omitempty"`
	TotalZ5Sec       *int     `json:"total_hr_z5_sec,omitempty"`
}

func (s *DB) WorkoutZoneSeconds(input health.WorkoutZoneInput) ([5]int, error) {
	var result [5]int
	payload, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	ctx, cancel := queryCtx()
	defer cancel()
	err = s.pool.QueryRow(ctx, dbtmetrics.WorkoutZoneSecondsSQL(), json.RawMessage(payload)).Scan(&result)
	return result, err
}

// UpsertWorkout inserts or updates a workout keyed by external_id (the HAE
// UUID). The conflict resolution always replaces the row on re-upload — HAE
// occasionally re-emits a workout with refined samples after Apple Watch
// re-sync, and we want the latest snapshot to win.
//
// A new workout, or one whose start, end or any stored column changed, marks the local dates it
// reaches in the day stress dirty in the same transaction (old and new range,
// gridWorkoutDates): the next derived-state pass rebuilds them. It starts no
// refresh, report or notification itself; an identical resend marks
// nothing. A receipt older than the live one that wrote the row changes
// nothing: a delayed replay never undoes a newer upload.
func (s *DB) UpsertWorkout(healthRecordID int64, w Workout) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	ctx, cancel := queryCtx()
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("upsert workout %s: %w", w.ExternalID, err)
	}
	defer tx.Rollback(ctx)
	// Journal before the source row, the lock order of every ingest path.
	state, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return fmt.Errorf("upsert workout %s: %w", w.ExternalID, err)
	}
	var oldStart, oldEnd time.Time
	var contentChanged, newerStored bool
	existed := true
	// Every stored column that feeds a derived result is compared in the same
	// statement that locks the row, so an identical resend reads as unchanged.
	if err := tx.QueryRow(ctx, `SELECT start_time, end_time,
			(name, start_time, end_time, duration_sec, is_indoor, location,
			 CASE WHEN pulse_source IS NULL THEN avg_hr_bpm END, max_hr_bpm,
			 energy_kcal, intensity, distance_km, avg_speed_kmh, max_speed_kmh, elevation_up_m,
			 step_count_total, step_cadence_spm, temperature_c, humidity_pct,
			 hr_z1_sec, hr_z2_sec, hr_z3_sec, hr_z4_sec, hr_z5_sec)
			IS DISTINCT FROM
			($2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24),
			$25::bigint > 0 AND origin = 'live' AND COALESCE(health_record_id, 0) > $25::bigint
		FROM workouts WHERE external_id = $1 FOR UPDATE`,
		w.ExternalID,
		w.Name, w.StartTime, w.EndTime, w.DurationSec,
		w.IsIndoor, nullableString(w.Location),
		w.AvgHRBPM, w.MaxHRBPM, w.EnergyKcal, w.Intensity,
		w.DistanceKm, w.AvgSpeedKmh, w.MaxSpeedKmh, w.ElevationUpM,
		w.StepCountTotal, w.StepCadenceSpm, w.TemperatureC, w.HumidityPct,
		w.HRZ1Sec, w.HRZ2Sec, w.HRZ3Sec, w.HRZ4Sec, w.HRZ5Sec, healthRecordID).
		Scan(&oldStart, &oldEnd, &contentChanged, &newerStored); errors.Is(err, pgx.ErrNoRows) {
		existed = false
	} else if err != nil {
		return fmt.Errorf("upsert workout %s: %w", w.ExternalID, err)
	}
	if newerStored {
		return nil
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO workouts (
			health_record_id, external_id, name, start_time, end_time, duration_sec,
			is_indoor, location, avg_hr_bpm, max_hr_bpm, energy_kcal, intensity,
			distance_km, avg_speed_kmh, max_speed_kmh, elevation_up_m,
			step_count_total, step_cadence_spm, temperature_c, humidity_pct,
			hr_z1_sec, hr_z2_sec, hr_z3_sec, hr_z4_sec, hr_z5_sec,
			origin, import_run_id, source_snapshot_at, source_name
		) VALUES (
			$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,
			'live', NULL, NOW(), $26
		)
		ON CONFLICT (external_id) DO UPDATE SET
			received_at = NOW(),
			health_record_id = excluded.health_record_id,
			name = excluded.name,
			start_time = excluded.start_time,
			end_time = excluded.end_time,
			duration_sec = excluded.duration_sec,
			is_indoor = excluded.is_indoor,
			location = excluded.location,
			avg_hr_bpm = COALESCE(excluded.avg_hr_bpm, CASE WHEN workouts.pulse_source IS NOT NULL THEN workouts.avg_hr_bpm END),
			pulse_source = CASE WHEN excluded.avg_hr_bpm IS NULL THEN workouts.pulse_source END,
			source_name = COALESCE(excluded.source_name, workouts.source_name),
			max_hr_bpm = excluded.max_hr_bpm,
			energy_kcal = excluded.energy_kcal,
			intensity = excluded.intensity,
			distance_km = excluded.distance_km,
			avg_speed_kmh = excluded.avg_speed_kmh,
			max_speed_kmh = excluded.max_speed_kmh,
			elevation_up_m = excluded.elevation_up_m,
			step_count_total = excluded.step_count_total,
			step_cadence_spm = excluded.step_cadence_spm,
			temperature_c = excluded.temperature_c,
			humidity_pct = excluded.humidity_pct,
			hr_z1_sec = excluded.hr_z1_sec,
			hr_z2_sec = excluded.hr_z2_sec,
			hr_z3_sec = excluded.hr_z3_sec,
			hr_z4_sec = excluded.hr_z4_sec,
			hr_z5_sec = excluded.hr_z5_sec,
			origin = 'live',
			import_run_id = NULL,
			source_snapshot_at = NOW()
	`,
		nullableInt64(healthRecordID),
		w.ExternalID, w.Name, w.StartTime, w.EndTime, w.DurationSec,
		w.IsIndoor, nullableString(w.Location),
		w.AvgHRBPM, w.MaxHRBPM, w.EnergyKcal, w.Intensity,
		w.DistanceKm, w.AvgSpeedKmh, w.MaxSpeedKmh, w.ElevationUpM,
		w.StepCountTotal, w.StepCadenceSpm, w.TemperatureC, w.HumidityPct,
		w.HRZ1Sec, w.HRZ2Sec, w.HRZ3Sec, w.HRZ4Sec, w.HRZ5Sec,
		nullableString(cleanSourceName(w.SourceName)),
	)
	if err != nil {
		return fmt.Errorf("upsert workout %s: %w", w.ExternalID, err)
	}
	if err := fillWorkoutPulse(ctx, tx, "w.external_id = $1", w.ExternalID); err != nil {
		return fmt.Errorf("upsert workout %s: %w", w.ExternalID, err)
	}
	if !existed || contentChanged || !oldStart.Equal(w.StartTime) || !oldEnd.Equal(w.EndTime) {
		loc := s.reportTZLocationContext(ctx)
		dates := s.gridWorkoutDates(ctx, w.StartTime, w.EndTime, loc)
		if existed {
			dates = append(dates, s.gridWorkoutDates(ctx, oldStart, oldEnd, loc)...)
		}
		if err := s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, dates, nil); err != nil {
			return fmt.Errorf("upsert workout %s: mark dirty: %w", w.ExternalID, err)
		}
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		return fmt.Errorf("upsert workout %s: %w", w.ExternalID, err)
	}
	return nil
}

// ListWorkouts returns workouts whose start_time falls in [from, to], sorted
// most-recent first. nameFilter, if non-empty, matches workouts.name exactly
// (e.g. "Outdoor Run").
func (s *DB) ListWorkouts(from, to time.Time, nameFilter string) ([]Workout, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	q := `SELECT
			external_id, name, start_time, end_time, duration_sec,
			is_indoor, COALESCE(location, ''),
			avg_hr_bpm, max_hr_bpm, energy_kcal, intensity,
			distance_km, avg_speed_kmh, max_speed_kmh, elevation_up_m,
			step_count_total, step_cadence_spm, temperature_c, humidity_pct,
			hr_z1_sec, hr_z2_sec, hr_z3_sec, hr_z4_sec, hr_z5_sec
		FROM ` + s.productArchiveRelation(ctx, "workouts", "tenant_native_workout_v1") + `
		WHERE start_time >= $1 AND start_time <= $2`
	args := []any{from, to}
	if nameFilter != "" {
		q += ` AND name = $3`
		args = append(args, nameFilter)
	}
	q += ` ORDER BY start_time DESC`

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list workouts: %w", err)
	}
	defer rows.Close()

	var out []Workout
	for rows.Next() {
		var w Workout
		if err := rows.Scan(
			&w.ExternalID, &w.Name, &w.StartTime, &w.EndTime, &w.DurationSec,
			&w.IsIndoor, &w.Location,
			&w.AvgHRBPM, &w.MaxHRBPM, &w.EnergyKcal, &w.Intensity,
			&w.DistanceKm, &w.AvgSpeedKmh, &w.MaxSpeedKmh, &w.ElevationUpM,
			&w.StepCountTotal, &w.StepCadenceSpm, &w.TemperatureC, &w.HumidityPct,
			&w.HRZ1Sec, &w.HRZ2Sec, &w.HRZ3Sec, &w.HRZ4Sec, &w.HRZ5Sec,
		); err != nil {
			return nil, fmt.Errorf("scan workout: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// GetWorkout returns one workout by external_id, or nil if not found.
func (s *DB) GetWorkout(externalID string) (*Workout, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	var w Workout
	err := s.pool.QueryRow(ctx, `
		SELECT
			external_id, name, start_time, end_time, duration_sec,
			is_indoor, COALESCE(location, ''),
			avg_hr_bpm, max_hr_bpm, energy_kcal, intensity,
			distance_km, avg_speed_kmh, max_speed_kmh, elevation_up_m,
			step_count_total, step_cadence_spm, temperature_c, humidity_pct,
			hr_z1_sec, hr_z2_sec, hr_z3_sec, hr_z4_sec, hr_z5_sec
		FROM `+s.productArchiveRelation(ctx, "workouts", "tenant_native_workout_v1")+` WHERE external_id = $1`,
		externalID,
	).Scan(
		&w.ExternalID, &w.Name, &w.StartTime, &w.EndTime, &w.DurationSec,
		&w.IsIndoor, &w.Location,
		&w.AvgHRBPM, &w.MaxHRBPM, &w.EnergyKcal, &w.Intensity,
		&w.DistanceKm, &w.AvgSpeedKmh, &w.MaxSpeedKmh, &w.ElevationUpM,
		&w.StepCountTotal, &w.StepCadenceSpm, &w.TemperatureC, &w.HumidityPct,
		&w.HRZ1Sec, &w.HRZ2Sec, &w.HRZ3Sec, &w.HRZ4Sec, &w.HRZ5Sec,
	)
	if err != nil {
		// pgx surfaces a sentinel for empty rows — match it explicitly so
		// the not-found path doesn't depend on the wording of the driver's
		// error message.
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get workout %s: %w", externalID, err)
	}
	return &w, nil
}

// ListWorkoutTypes returns distinct workout names with counts and the date
// range observed for each. Order: most-frequent first.
func (s *DB) ListWorkoutTypes() ([]WorkoutTypeCount, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := s.pool.Query(ctx, dbtmetrics.WorkoutTypeSQL())
	if err != nil {
		return nil, fmt.Errorf("list workout types: %w", err)
	}
	defer rows.Close()
	var out []WorkoutTypeCount
	for rows.Next() {
		var t WorkoutTypeCount
		if err := rows.Scan(&t.Name, &t.Count, &t.FirstSeen, &t.LastSeen); err != nil {
			return nil, fmt.Errorf("scan workout type: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// WorkoutStats returns aggregate counters for workouts in [from, to],
// optionally filtered by name. AVG/MAX HR are weighted equally per workout
// (no duration weighting) — for typical workouts of similar length this is
// close enough; callers wanting precise weighting should aggregate from the
// row list.
func (s *DB) WorkoutStats(from, to time.Time, nameFilter string) (WorkoutStats, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	return withDecisionJournal(ctx, s, func(db *DB, capture bool) (WorkoutStats, error) {
		q := dbtmetrics.WorkoutPeriodSQL(nameFilter != "")
		args := []any{from, to}
		if nameFilter != "" {
			args = append(args, nameFilter)
		}

		if capture {
			args = []any{from.UTC(), to.UTC(), nameFilter}
			q = workoutPeriodReceiptSQL
		}

		var st WorkoutStats
		err := db.pool.QueryRow(ctx, q, args...).Scan(
			&st.Count, &st.TotalDurationSec,
			&st.TotalDistanceKm, &st.TotalEnergyKcal,
			&st.AvgHRBPM, &st.MaxHRBPM,
			&st.TotalZ1Sec, &st.TotalZ2Sec, &st.TotalZ3Sec, &st.TotalZ4Sec, &st.TotalZ5Sec,
		)
		if err != nil {
			return WorkoutStats{}, fmt.Errorf("workout stats: %w", err)
		}
		return st, nil
	})
}

// nullableString returns NULL for empty strings (avoids storing "" instead
// of NULL for optional location).
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nullableInt64 returns NULL for zero values (so we don't FK-reference a
// non-existent health_records row).
func nullableInt64(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}
