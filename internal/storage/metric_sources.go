package storage

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"

	"github.com/jackc/pgx/v5"
)

// metricSourcesTableDDL (contract 42) keeps the HealthKit sources the app
// reported, per display name (the source key of points). device_kind is the
// resolved kind of the name, the same on all its rows, NULL when the
// display-name rule decides (device_kind_v1).
const metricSourcesTableDDL = `CREATE TABLE IF NOT EXISTS metric_sources (
	source_name TEXT NOT NULL,
	source_bundle TEXT NOT NULL,
	source_product_type TEXT NOT NULL,
	device_kind TEXT,
	first_seen TIMESTAMPTZ NOT NULL,
	last_seen TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (source_name, source_bundle, source_product_type)
)`

// MetricSource is one HealthKit source of an upload: the display name its
// points carry and the fields that say which device it is.
type MetricSource struct {
	Name        string
	Bundle      string
	ProductType string
}

// sourceKinds holds the reported device kind per source name. A name it does
// not know is classified by the display-name rule, so a nil map is valid.
type sourceKinds map[string]string

func (k sourceKinds) of(name string) string {
	if kind := k[name]; kind != "" {
		return kind
	}
	return dbtmetrics.DeviceKind(name)
}

func loadSourceKinds(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) (sourceKinds, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT source_name, device_kind FROM metric_sources WHERE device_kind IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("read metric sources: %w", err)
	}
	defer rows.Close()
	kinds := sourceKinds{}
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return nil, err
		}
		kinds[name] = kind
	}
	return kinds, rows.Err()
}

// SaveMetricSources stores the sources of an upload and the device kind of
// each name. A name whose variants report different kinds has none and keeps
// the display-name rule. When the kind a name had until now changes, its
// unsettled dates are marked dirty; settled days keep their values, like
// after any late data.
func (s *DB) SaveMetricSources(ctx context.Context, sources []MetricSource, now time.Time) error {
	if len(sources) == 0 {
		return nil
	}
	byName := map[string][]MetricSource{}
	for _, source := range sources {
		byName[source.Name] = append(byName[source.Name], source)
	}
	// Most uploads repeat what is stored: nothing to write once a day's
	// last_seen is in.
	known := map[MetricSource]bool{}
	rows, err := s.pool.Query(ctx, `SELECT source_name, source_bundle, source_product_type FROM metric_sources
		WHERE source_name = ANY($1) AND last_seen > $2`, slices.Collect(maps.Keys(byName)), now.Add(-24*time.Hour))
	if err != nil {
		return fmt.Errorf("read metric sources: %w", err)
	}
	for rows.Next() {
		var source MetricSource
		if err := rows.Scan(&source.Name, &source.Bundle, &source.ProductType); err != nil {
			rows.Close()
			return err
		}
		known[source] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if !slices.ContainsFunc(sources, func(source MetricSource) bool { return !known[source] }) {
		return nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The cache journal row comes first, as in every other writer.
	if _, err := lockCacheMaintenanceRow(ctx, tx); err != nil {
		return err
	}
	before, err := loadSourceKinds(ctx, tx)
	if err != nil {
		return err
	}
	var changed []string
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		for _, source := range byName[name] {
			if _, err := tx.Exec(ctx, `INSERT INTO metric_sources (source_name, source_bundle, source_product_type, first_seen, last_seen)
				VALUES ($1,$2,$3,$4,$4)
				ON CONFLICT (source_name, source_bundle, source_product_type) DO UPDATE
				SET last_seen = GREATEST(metric_sources.last_seen, EXCLUDED.last_seen)`,
				source.Name, source.Bundle, source.ProductType, now.UTC()); err != nil {
				return fmt.Errorf("save metric source: %w", err)
			}
		}
		kind, err := resolveSourceKind(ctx, tx, name)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE metric_sources SET device_kind=NULLIF($2,'')
			WHERE source_name=$1 AND device_kind IS DISTINCT FROM NULLIF($2,'')`, name, kind); err != nil {
			return fmt.Errorf("save source kind: %w", err)
		}
		if (sourceKinds{name: kind}).of(name) != before.of(name) {
			changed = append(changed, name)
		}
	}
	if len(changed) > 0 {
		today := now.In(s.reportTZLocationContext(ctx)).Format(isoDate)
		dates, err := queryStrings(ctx, tx, `SELECT DISTINCT substring(hour,1,10) FROM hourly_metrics
			WHERE source = ANY($1) AND substring(hour,1,10) BETWEEN $2 AND $3`, changed, subtractDays(today, gridSettledDays), today)
		if err != nil {
			return err
		}
		if len(dates) > 0 {
			if err := s.MarkCacheDirtyTx(ctx, tx, dates); err != nil {
				return fmt.Errorf("mark source dates dirty: %w", err)
			}
		}
	}
	return s.commitBriefingWrite(ctx, tx)
}

// resolveSourceKind returns the one kind the stored variants of a name
// report, or "" when none of them decides or they disagree.
func resolveSourceKind(ctx context.Context, tx pgx.Tx, name string) (string, error) {
	rows, err := tx.Query(ctx, `SELECT source_bundle, source_product_type FROM metric_sources WHERE source_name=$1`, name)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	found, conflict := "", false
	for rows.Next() {
		var bundle, product string
		if err := rows.Scan(&bundle, &product); err != nil {
			return "", err
		}
		kind := dbtmetrics.ReportedDeviceKind(bundle, product)
		if kind == "" {
			continue
		}
		conflict = conflict || found != "" && found != kind
		found = kind
	}
	if conflict {
		found = ""
	}
	return found, rows.Err()
}

func queryStrings(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
