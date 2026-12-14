//go:build stand

package handler

import (
	"context"
	"strings"

	"health-receiver/internal/storage"
)

// StandReplayPending runs one pass of the tenant ticker, including its FIFO barrier.
func (h *Handler) StandReplayPending(ctx context.Context, db *storage.DB) int {
	return h.replayPending(ctx, db)
}

// StandSeedNight restores only the night channels before the recovery window.
func StandSeedNight(ctx context.Context, db *storage.DB, id int64, body []byte, kind, floor string, seen map[[2]string]float64) error {
	parsed, err := parseMetricPayload(body)
	if err != nil {
		return err
	}
	var points []storage.MetricPoint
	for _, p := range filterPointsByKind(parsed.Points, kind) {
		if p.Date < floor {
			continue
		}
		if p.MetricName == "heart_rate" {
			k := [2]string{p.Date, p.Source}
			if q, ok := seen[k]; ok && q == p.Qty {
				continue
			}
			seen[k] = p.Qty
		}
		if p.MetricName == "heart_rate" || p.MetricName == "heart_rate_variability" || p.MetricName == "night_sleep_total" || strings.HasPrefix(p.MetricName, "sleep_") {
			points = append(points, p)
		}
	}
	var coverage []storage.NightSleepCoverageCommitment
	for _, v := range parsed.NightSleepCoverage {
		if v.WakeDate >= floor {
			coverage = append(coverage, v)
		}
	}
	if _, _, err = db.InsertAcceptedPointsWithDates(id, points, coverage); err != nil {
		return err
	}
	for _, v := range parsed.SleepPeriodCoverage {
		if v.WakeDate < floor {
			continue
		}
		if _, err = db.ApplyIngestSleepPeriodSnapshot(ctx, id, v, parsed.CompletedSleepEpisodes[v.WakeDate]); err != nil {
			return err
		}
	}
	return nil
}
