package ui

import (
	"context"
	"errors"
	"fmt"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/storage"
)

// Step errors let sleepNights keep its per-step HTTP messages while the same
// reads can be reused by other composers.
var (
	errSleepMetricsRead  = errors.New("could not read sleep metrics")
	errSleepSourcesRead  = errors.New("could not read sleep sources")
	errSleepAssessFailed = errors.New("could not assess sleep nights")
)

// latestSleepNightDate returns the newest date with sleep_total data, or ""
// when there is none.
func latestSleepNightDate(_ context.Context, db *storage.DB, legacy bool) (string, error) {
	_, newest, err := db.MetricDateRangeForContract("sleep_total", legacy)
	if err != nil {
		return "", fmt.Errorf("%w: latest sleep_total date: %w", errSleepMetricsRead, err)
	}
	return newest, nil
}

// readSleepNightSeries reads the six sleep_* day series, the per-night
// sources and the canonical assessments for [from, to] (both YYYY-MM-DD).
func readSleepNightSeries(ctx context.Context, db *storage.DB, from, to string, legacy bool) (clientapi.SleepNightMetricSeries, error) {
	var series clientapi.SleepNightMetricSeries
	for _, target := range []struct {
		metric string
		dst    *[]storage.DataPoint
	}{
		{"sleep_total", &series.Total},
		{"sleep_deep", &series.Deep},
		{"sleep_rem", &series.REM},
		{"sleep_core", &series.Core},
		{"sleep_unspecified", &series.Unspecified},
		{"sleep_awake", &series.Awake},
	} {
		agg := "AVG"
		if !legacy {
			agg = storage.CurrentMetricAggregation(target.metric, "")
		}
		points, err := db.MetricDataForContractContext(ctx, target.metric, from, to+" 23:59:59", "day", agg, legacy)
		if err != nil {
			return series, fmt.Errorf("%w: %s: %w", errSleepMetricsRead, target.metric, err)
		}
		*target.dst = points
	}
	sources, err := db.SleepNightSources(ctx, from, to+" 23:59:59")
	if err != nil {
		return series, fmt.Errorf("%w: %w", errSleepSourcesRead, err)
	}
	series.Sources = sources
	series.Assessments, err = db.AssessSleepNights(ctx, clientapi.SleepNightRows(series))
	if err != nil {
		return series, fmt.Errorf("%w: %w", errSleepAssessFailed, err)
	}
	return series, nil
}
