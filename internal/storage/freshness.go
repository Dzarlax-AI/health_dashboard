package storage

import (
	"context"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// MetricsLastSeen returns the most recent data timestamp per requested metric.
// Metrics with no data ever are absent from the returned map (callers should
// treat "missing key" identically to "very old").
//
// The query reads metric_points.date (TEXT timestamp) — the same field used
// everywhere else for time ordering. Source is ignored: we only care that
// *some* device wrote *some* point recently. The unique key
// (metric_name, date, source) serves MAX(date) per metric as an index-only
// scan; idx_points_metric_date covers (metric_name, day) lookups elsewhere.
func (s *DB) MetricsLastSeen(metrics ...string) map[string]time.Time {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.MetricsLastSeenContext(ctx, metrics...)
}

// MetricsLastSeenContext is MetricsLastSeen bounded by the caller's ctx. A
// cancelled lookup returns what MetricsLastSeen returns on a failed query: no
// freshness information.
func (s *DB) MetricsLastSeenContext(ctx context.Context, metrics ...string) map[string]time.Time {
	out := map[string]time.Time{}
	if len(metrics) == 0 {
		return out
	}

	// Build $1, $2, ... placeholders. We can't use ANY($1) cleanly with pgx
	// SimpleProtocol mode + array binding, so expand inline.
	placeholders := make([]string, len(metrics))
	args := make([]any, len(metrics))
	for i, m := range metrics {
		placeholders[i] = "$" + strconv.Itoa(i+1)
		args[i] = m
	}

	query := `
		SELECT metric_name, MAX(date)
		  FROM metric_points
		 WHERE metric_name IN (` + strings.Join(placeholders, ",") + `)
		 GROUP BY metric_name`

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return out
	}
	defer rows.Close()

	for rows.Next() {
		var name, dateStr string
		if err := rows.Scan(&name, &dateStr); err != nil {
			continue
		}
		if t, perr := parseMetricDate(dateStr); perr == nil {
			out[name] = t
		}
	}
	if err := rows.Err(); err != nil {
		// Same outcome as a failed query: no freshness information, never a
		// silently partial map.
		log.Printf("MetricsLastSeen iterate: %v", err)
		return map[string]time.Time{}
	}
	return out
}

// SourceFreshness is the silence of one data source as dbt calculates it
// (macro data_freshness_v1). AgeHours is whole hours since the last write
// (never negative) and only meaningful when Known. Stale is true for an unknown
// source and for one older than its threshold, which only the macro holds.
type SourceFreshness struct {
	Known        bool
	Stale        bool
	LastSeen     time.Time
	AgeHours     int
	SilenceHours int
}

// DataFreshness is the freshness of the three sources the reports gate on:
// sleep (sleep_total), watch (the fresher of HRV and resting heart rate) and
// phone (step_count, written by phone and watch).
type DataFreshness struct {
	Sleep, Watch, Phone SourceFreshness
}

// DataFreshnessContext evaluates the freshness of the sources at now. Go only
// reads the macro's rows. A failed or cancelled lookup reports every source
// unknown and stale (no freshness information), as the former last-seen map did.
func (s *DB) DataFreshnessContext(ctx context.Context, now time.Time) DataFreshness {
	unknown := SourceFreshness{Stale: true}
	out := DataFreshness{Sleep: unknown, Watch: unknown, Phone: unknown}
	rows, err := s.pool.Query(ctx, dbtmetrics.DataFreshnessSQL(), now)
	if err != nil {
		return out
	}
	defer rows.Close()
	parsed := out
	for rows.Next() {
		var grp string
		var f SourceFreshness
		var seen *float64
		var age *int
		if err := rows.Scan(&grp, &f.Known, &seen, &age, &f.SilenceHours, &f.Stale); err != nil {
			return out
		}
		if seen != nil {
			sec := math.Floor(*seen)
			f.LastSeen = time.Unix(int64(sec), int64((*seen-sec)*1e9)).UTC()
		}
		if age != nil {
			f.AgeHours = *age
		}
		switch grp {
		case "sleep":
			parsed.Sleep = f
		case "watch":
			parsed.Watch = f
		case "phone":
			parsed.Phone = f
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("DataFreshness iterate: %v", err)
		return out
	}
	return parsed
}

// DataFreshness is DataFreshnessContext with the default query timeout.
func (s *DB) DataFreshness(now time.Time) DataFreshness {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.DataFreshnessContext(ctx, now)
}
