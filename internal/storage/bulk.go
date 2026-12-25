package storage

import (
	"fmt"
)

// BulkInsertPoints creates a single lightweight health_records row (no payload
// body — the source of truth is the original export file) and bulk-inserts the
// parsed metric_points. Duplicates are silently ignored (ON CONFLICT DO NOTHING).
// Returns the number of rows actually inserted.
func (s *DB) BulkInsertPoints(description string, points []MetricPoint) (int, error) {
	points = dropImplausiblePoints(points, "BulkInsertPoints")
	if len(points) == 0 {
		return 0, nil
	}
	spill := s.gridPointSpillDates(points)
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()

	ctx, cancel := longCtx()
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var recordID int64
	err = tx.QueryRow(ctx,
		`INSERT INTO health_records (automation_name, content_type, payload)
		 VALUES ($1, 'apple-health-import', $2)
		 RETURNING id`,
		description, fmt.Sprintf("%d points", len(points)),
	).Scan(&recordID)
	if err != nil {
		return 0, fmt.Errorf("insert health_record: %w", err)
	}
	state, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("mark bulk-inserted cache dates dirty: %w", err)
	}

	inserted := 0
	for _, p := range points {
		ct, err := tx.Exec(ctx, `INSERT INTO metric_points
			(health_record_id, metric_name, units, date, qty, source)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT DO NOTHING`,
			recordID, p.MetricName, p.Units, p.Date, p.Qty, p.Source)
		if err != nil {
			return inserted, fmt.Errorf("insert %s/%s: %w", p.MetricName, p.Date, err)
		}
		if ct.RowsAffected() > 0 {
			inserted++
		}
	}

	aliases, err := stepAliasDates(ctx, tx, stepMutationDates(points))
	if err != nil {
		return 0, err
	}
	if err = s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, append(append(cacheDatesFromPoints(points), aliases...), spill...), nil); err != nil {
		return 0, err
	}
	if err = refreshStepAliasDates(ctx, tx, aliases); err != nil {
		return 0, err
	}
	return inserted, s.commitBriefingWrite(ctx, tx)
}
