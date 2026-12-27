package storage

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/health"
)

// AttachLatestValues fills the briefing's "latest known value with its day"
// fields: Today (profile-local calendar day), ReadinessLatest, EnergyLatest,
// LoadLatest and SleepScoreLatest. Existing fields keep their meaning; clients compare the dates with Today and
// show a short date next to a value that is not today's.
func (s *DB) AttachLatestValues(ctx context.Context, resp *health.BriefingResponse) {
	if resp == nil {
		return
	}
	timings := StageTimingsFrom(ctx)
	endSettings := timings.Track("latest_values_settings")
	resp.Today = s.Today()
	endSettings()

	// Load: independent of the energy bank and of the night.
	endLoad := timings.Track("latest_values_load")
	if load, err := s.latestLoadValue(ctx, resp.Today); err != nil {
		log.Printf("[LATEST_VALUES] load: %v", err)
	} else {
		resp.LoadLatest = load
	}
	endLoad()

	endSleep := timings.Track("latest_values_sleep_score")
	if score, err := s.latestSleepScore(ctx, resp.Today); err != nil {
		log.Printf("[LATEST_VALUES] sleep score: %v", err)
	} else {
		resp.SleepScoreLatest = score
	}
	endSleep()

	// Readiness: a served score belongs to the newest data day (resp.Date).
	// Without one (missing or stale), the newest scored day of the history
	// stands in with its own date.
	served := resp.ReadinessServing != nil && resp.ReadinessServing.Status != "missing" && resp.ReadinessServing.Status != "stale"
	if score := resp.ReadinessDisplayScore; served && !resp.ReadinessNoScore() && resp.Date != "" {
		resp.ReadinessLatest = &health.DatedValue{Value: float64(score), Date: resp.Date}
	} else if points, err := s.GetReadinessHistoryContext(ctx, 30); err != nil {
		log.Printf("[LATEST_VALUES] readiness: %v", err)
	} else {
		for i := len(points) - 1; i >= 0; i-- {
			if !points[i].NoScore && points[i].Date != "" {
				resp.ReadinessLatest = &health.DatedValue{Value: float64(points[i].Score), Date: points[i].Date}
				break
			}
		}
		if resp.ReadinessLatest == nil {
			// No scored day in the served window: the newest stored score of
			// any age, with its own date (never a 0 or an average).
			var date string
			var score float64
			endStored := timings.Track("latest_values_stored_score")
			err := s.pool.QueryRow(ctx, `select date, display_score::float8 from grid_daily_readiness
				where display_score is not null order by date desc limit 1`).Scan(&date, &score)
			endStored()
			if err == nil {
				resp.ReadinessLatest = &health.DatedValue{Value: score, Date: date}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				log.Printf("[LATEST_VALUES] readiness fallback: %v", err)
			}
		}
	}

	// Energy: the displayed bank wins; when it is hidden as stale or absent,
	// fall back to the newest stored snapshot with its own day.
	switch {
	case resp.EnergyBankStatus != "stale" && resp.EnergyBank != nil && resp.Date != "" &&
		(resp.EnergyBank.ValueDate != "" || !slices.Contains(resp.EnergyBank.Flags, "missing_sleep_input")):
		resp.EnergyLatest = &health.DatedValue{Value: float64(clampPercent(resp.EnergyBank.Current)), Date: cmp.Or(resp.EnergyBank.ValueDate, resp.Date)}
	case resp.EnergyBankStatus != "stale" && resp.EnergyBank == nil && resp.EnergyBankCurrent != nil && resp.Date != "":
		resp.EnergyLatest = &health.DatedValue{Value: float64(clampPercent(*resp.EnergyBankCurrent)), Date: resp.Date}
	default:
		endEnergy := timings.Track("latest_values_energy")
		latest, err := s.latestEnergyValue(ctx, resp.Today)
		endEnergy()
		if err != nil {
			log.Printf("[LATEST_VALUES] energy: %v", err)
		} else {
			resp.EnergyLatest = latest
		}
	}
}

// latestLoadValue returns the newest load of the unified grid with its day, or
// nil when no day has one. grid_daily_composites keeps today's load of the
// latest measured hour while later hours are still accruing.
func (s *DB) latestLoadValue(ctx context.Context, today string) (*health.DatedValue, error) {
	var v health.DatedValue
	// load_f4 is the load of a short history, before the person has a norm of their own:
	// the Energy screen shows it in the same place.
	err := s.pool.QueryRow(ctx, `select date, coalesce(load_pct, load_f4)::float8 from grid_daily_composites
		where date <= $1 and coalesce(load_pct, load_f4) is not null order by date desc limit 1`, today).Scan(&v.Date, &v.Value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// latestSleepScore returns the newest stored sleep score with its wake date, or
// nil when no night has one.
func (s *DB) latestSleepScore(ctx context.Context, today string) (*health.DatedValue, error) {
	var v health.DatedValue
	err := s.pool.QueryRow(ctx, `select date, (sleep_quality->>'score_pct')::float8 from grid_daily_guidance
		where date <= $1 and sleep_quality->>'score_pct' is not null and sleep_quality->>'confidence' <> $2
		order by date desc limit 1`, today, health.SleepQualityConfidenceMissing).Scan(&v.Date, &v.Value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// latestEnergyValue returns the newest energy snapshot bank with its day, or
// nil when the tenant has no snapshot.
func (s *DB) latestEnergyValue(ctx context.Context, today string) (*health.DatedValue, error) {
	var date string
	var bank int
	err := s.pool.QueryRow(ctx, `
		SELECT date, bank
		FROM `+s.productArchiveRelation(ctx, "energy_snapshots", "tenant_native_energy_snapshot_v1")+`
		WHERE date <= $1 AND NOT ('missing_sleep_input'=ANY(flags)) AND NOT ($2=ANY(flags))
		ORDER BY date DESC, formula_version DESC, ts_bucket DESC
		LIMIT 1`, today, energySnapshotStaleFlag).Scan(&date, &bank)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	snap := LatestEnergySnapshot{Bank: bank}
	if err := s.settleEnergy(ctx, date, &snap); err != nil {
		return nil, err
	}
	return &health.DatedValue{Value: float64(clampPercent(snap.Bank)), Date: date}, nil
}

func clampPercent(v int) int {
	return max(0, min(100, v))
}
