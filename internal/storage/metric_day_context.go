package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

type MetricContextSeries struct {
	Metric, Sleep, Load, Recovery []MetricQuantityPoint
}
type MetricDayContext struct {
	PriorDate, Eve, PriorEve                          string
	Date                                              string
	Value, Prior                                      float64
	SleepMinutes, ActiveKcal, Recovery, PriorRecovery *int
}

// Read only the current profile's daily series. Never backfill missing scores
// on this path. A missing source must not prevent a separate comparison.
func (s *DB) MetricContextSources(ctx context.Context, today string, points []MetricQuantityPoint) MetricContextSeries {
	sources := MetricContextSeries{Metric: points}
	from, to := subtractDays(today, 15), subtractDays(today, 1)
	sleepCtx, cancel := context.WithTimeout(ctx, 140*time.Millisecond)
	nights, err := s.sleepSummaryContext(sleepCtx, from, to)
	cancel()
	if err == nil {
		for _, night := range nights {
			sources.Sleep = append(sources.Sleep, MetricQuantityPoint{Date: night.Date, Qty: night.Total})
		}
	}
	loadCtx, cancel := context.WithTimeout(ctx, 140*time.Millisecond)
	if catalog, err := s.ReadMetricCatalog(loadCtx, false); err == nil {
		for _, m := range catalog {
			if m.Name == "active_energy" && m.UnitStatus == MetricUnitKnown && m.Units == "kcal" {
				if load, _, err := s.MetricQuantitiesForContractWithProvenance(loadCtx, m.Name, from, to, "day", "SUM", false); err == nil {
					sources.Load = load
				}
				break
			}
		}
	}
	cancel()
	scoreCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	var pts []health.ReadinessPoint
	handled, err := s.withActiveSleepRollout(scoreCtx, func(unit *DB, publication SleepRolloutPublication) error {
		if !s.sleepReadinessHistoryMu.TryLock() {
			return ErrReadinessHistoryBusy
		}
		defer s.sleepReadinessHistoryMu.Unlock()
		var readErr error
		pts, readErr = unit.servedSleepReadinessHistory(scoreCtx, publication, 15)
		return readErr
	})
	if !handled && err == nil {
		pts, err = s.readinessFromCacheThrough(scoreCtx, 15, today)
	}
	if err == nil && len(pts) > 0 && pts[len(pts)-1].Date >= subtractDays(today, 2) {
		for _, p := range pts {
			if !p.NoScore {
				sources.Recovery = append(sources.Recovery, MetricQuantityPoint{Date: p.Date, Qty: float64(p.Score)})
			}
		}
	}
	return sources
}

func (s *DB) MetricDayComparison(ctx context.Context, today, from, metric string, sources MetricContextSeries) (*MetricDayContext, error) {
	raw, err := json.Marshal(sources)
	if err != nil {
		return nil, err
	}
	var c MetricDayContext
	err = s.pool.QueryRow(ctx, dbtmetrics.MetricDayContextSQL, today, from, metric, string(raw)).Scan(&c.Date, &c.Value, &c.Prior, &c.SleepMinutes, &c.ActiveKcal, &c.Recovery, &c.PriorRecovery, &c.PriorDate, &c.Eve, &c.PriorEve)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}
