package storage

import (
	"context"
	"errors"
	"log"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/health"
)

// AttachLatestValues fills the briefing's "latest known value with its day"
// fields: Today (profile-local calendar day), ReadinessLatest and EnergyLatest.
// Existing fields keep their meaning; clients compare the dates with Today and
// show a short date next to a value that is not today's.
func (s *DB) AttachLatestValues(ctx context.Context, resp *health.BriefingResponse) {
	if resp == nil {
		return
	}
	timings := StageTimingsFrom(ctx)
	endSettings := timings.Track("latest_values_settings")
	resp.Today = s.Today()
	endSettings()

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
			err := s.pool.QueryRow(ctx, `select date, readiness::float8 from daily_scores
				where readiness is not null and score_version = $1 order by date desc limit 1`, ScoreVersion).Scan(&date, &score)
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
	case resp.EnergyBank != nil && resp.Date != "":
		resp.EnergyLatest = &health.DatedValue{Value: float64(clampPercent(resp.EnergyBank.Current)), Date: resp.Date}
	case resp.EnergyBankCurrent != nil && resp.Date != "":
		resp.EnergyLatest = &health.DatedValue{Value: float64(clampPercent(*resp.EnergyBankCurrent)), Date: resp.Date}
	default:
		endEnergy := timings.Track("latest_values_energy")
		latest, err := s.latestEnergyValue(ctx)
		endEnergy()
		if err != nil {
			log.Printf("[LATEST_VALUES] energy: %v", err)
		} else {
			resp.EnergyLatest = latest
		}
	}
}

// latestEnergyValue returns the newest energy snapshot bank with its day, or
// nil when the tenant has no snapshot.
func (s *DB) latestEnergyValue(ctx context.Context) (*health.DatedValue, error) {
	var date string
	var bank int
	err := s.pool.QueryRow(ctx, `
		SELECT date, bank
		FROM `+s.productArchiveRelation(ctx, "energy_snapshots", "tenant_native_energy_snapshot_v1")+`
		ORDER BY ts_bucket DESC
		LIMIT 1`).Scan(&date, &bank)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &health.DatedValue{Value: float64(clampPercent(bank)), Date: date}, nil
}

func clampPercent(v int) int {
	return max(0, min(100, v))
}
