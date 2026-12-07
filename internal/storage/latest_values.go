package storage

import (
	"context"
	"errors"
	"log"

	"health-receiver/internal/health"
	"github.com/jackc/pgx/v5"
)

// AttachLatestValues fills the briefing's "latest known value with its day"
// fields: Today (profile-local calendar day), ReadinessLatest and EnergyLatest.
// Existing fields keep their meaning; clients compare the dates with Today and
// show a short date next to a value that is not today's.
func (s *DB) AttachLatestValues(ctx context.Context, resp *health.BriefingResponse) {
	if resp == nil {
		return
	}
	resp.Today = s.Today()

	// Readiness: the briefing score belongs to the newest data day (resp.Date).
	if resp.Date != "" {
		score := resp.ReadinessDisplayScore
		if score <= 0 {
			score = resp.ReadinessScore
		}
		if score > 0 {
			resp.ReadinessLatest = &health.DatedValue{Value: float64(score), Date: resp.Date}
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
		if latest, err := s.latestEnergyValue(ctx); err != nil {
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
