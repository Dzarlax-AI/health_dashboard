package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// SeriesSummary is the dbt summary of one bucketed series: unweighted mean,
// min, max and sum of bucket values, the newest value, and the first-to-last
// change. Not wired into handlers yet (wave B switches summary and readiness
// change to it).
type SeriesSummary struct {
	Points    int
	Avg       float64
	Min       float64
	Max       float64
	Sum       float64
	Last      float64
	FirstDate string
	LastDate  string
	First     float64
	// Delta is Last - First; HasChange is true from two points.
	Delta     float64
	HasChange bool
}

// SeriesSummaryGroupAll is the key of the whole-series summary.
const SeriesSummaryGroupAll = ""

var seriesSummarySQL = `with inputs as (
    select i."Grp" as grp,i."Ord" as ord,i."Date" as date,i."Qty" as qty
    from jsonb_to_recordset($1::jsonb) as i("Grp" text,"Ord" int,"Date" text,"Qty" float8)
), summary as (` + dbtmetrics.MetricSummarySQL("inputs") + `)
select grp,points,avg,min,max,sum,last,first_value,first_date,last_date,delta,has_change from summary`

// SummarizeSeries runs the shared dbt summary over named series (key "" is the
// whole series, other keys are sources). Points must be in ascending bucket
// order. Non-finite values are ignored; a series with no usable point is
// absent from the result.
func (s *DB) SummarizeSeries(ctx context.Context, series map[string][]DataPoint) (map[string]SeriesSummary, error) {
	type row struct {
		Grp  string
		Ord  int
		Date string
		Qty  float64
	}
	var rows []row
	for grp, points := range series {
		for i, p := range points {
			if math.IsNaN(p.Qty) || math.IsInf(p.Qty, 0) {
				continue // JSON cannot carry them; the macro ignores them too
			}
			rows = append(rows, row{Grp: grp, Ord: i, Date: p.Date, Qty: p.Qty})
		}
	}
	out := map[string]SeriesSummary{}
	if len(rows) == 0 {
		return out, nil
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, fmt.Errorf("marshal series summary inputs: %w", err)
	}
	res, err := s.pool.Query(ctx, seriesSummarySQL, json.RawMessage(payload))
	if err != nil {
		return nil, fmt.Errorf("summarize series: %w", err)
	}
	defer res.Close()
	for res.Next() {
		var grp string
		var v SeriesSummary
		if err := res.Scan(&grp, &v.Points, &v.Avg, &v.Min, &v.Max, &v.Sum, &v.Last, &v.First, &v.FirstDate, &v.LastDate, &v.Delta, &v.HasChange); err != nil {
			return nil, err
		}
		out[grp] = v
	}
	return out, res.Err()
}
