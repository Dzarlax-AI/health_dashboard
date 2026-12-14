package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	dbtmetrics "health-receiver/experiments/dbt_metrics"

	"github.com/jackc/pgx/v5"
)

// The MCP analytics tools hand daily points to dbt macros and keep only the
// response shaping in Go. Points keep the order the caller read them in, which
// fixes the float summation order and the earliest-date tie breaks.

type mcpPointRow struct {
	Grp string  `json:"grp"`
	D   string  `json:"d"`
	Q   float64 `json:"q"`
	Ord int64   `json:"ord"`
}

func mcpPointRows(grp string, points []DataPoint) []mcpPointRow {
	rows := make([]mcpPointRow, 0, len(points))
	for i, p := range points {
		rows = append(rows, mcpPointRow{Grp: grp, D: p.Date, Q: p.Qty, Ord: int64(i + 1)})
	}
	return rows
}

func mcpPayload(rows []mcpPointRow) (string, error) {
	if rows == nil {
		rows = []mcpPointRow{}
	}
	data, err := json.Marshal(rows)
	return string(data), err
}

// MCPPeriodValues is one period of a comparison: Value is the total for a SUM
// metric and the mean for an AVG metric. Value, Min, Max and AvgPerDay are nil
// for an empty period (no data is not zero); a measured zero stays 0.
// AvgPerDay is the total divided by days with data, not calendar days.
type MCPPeriodValues struct {
	Value        *float64
	Min          *float64
	Max          *float64
	AvgPerDay    *float64
	DataPoints   int
	DaysWithData int
}

// MCPPeriodCompare computes both periods and change_pct in dbt. ChangePct is
// nil when either period is empty or period A's value is 0.
func (s *DB) MCPPeriodCompare(ctx context.Context, isSum bool, a, b []DataPoint) (MCPPeriodValues, MCPPeriodValues, *float64, error) {
	payload, err := mcpPayload(append(mcpPointRows("a", a), mcpPointRows("b", b)...))
	if err != nil {
		return MCPPeriodValues{}, MCPPeriodValues{}, nil, fmt.Errorf("period compare payload: %w", err)
	}
	var pa, pb MCPPeriodValues
	var changePct *float64
	err = s.pool.QueryRow(ctx, dbtmetrics.MCPPeriodCompareSQL(isSum), payload).Scan(
		&pa.DataPoints, &pa.Value, &pa.Min, &pa.Max, &pa.DaysWithData, &pa.AvgPerDay,
		&pb.DataPoints, &pb.Value, &pb.Min, &pb.Max, &pb.DaysWithData, &pb.AvgPerDay,
		&changePct,
	)
	if err != nil {
		return MCPPeriodValues{}, MCPPeriodValues{}, nil, fmt.Errorf("period compare: %w", err)
	}
	return pa, pb, changePct, nil
}

// MCPAnomalyPoint is one scored day. Z and Mean/StdDev are rounded to 2 places
// as the tool reports them. IsAnomaly is decided on the unrounded z.
type MCPAnomalyPoint struct {
	BaselineN int
	Median    *float64
	Date      string
	Value     float64
	Z         float64
	Kind      string
	IsAnomaly bool
}

// MCPAnomalyScan is the result of MCPMetricAnomalies. Enough is false when the
// series has fewer than three points.
type MCPAnomalyScan struct {
	Scored int
	Enough bool
	Mean   float64
	StdDev float64
	Points []MCPAnomalyPoint
}

// MCPMetricAnomalies scores each point against the series mean and population
// SD. When SD is 0 no point is flagged.
func (s *DB) MCPMetricAnomalies(ctx context.Context, points []DataPoint, sigma float64) (MCPAnomalyScan, error) {
	payload, err := mcpPayload(mcpPointRows("", points))
	if err != nil {
		return MCPAnomalyScan{}, fmt.Errorf("anomaly payload: %w", err)
	}
	rows, err := s.pool.Query(ctx, dbtmetrics.MCPMetricAnomaliesSQL(), payload, sigma)
	if err != nil {
		return MCPAnomalyScan{}, fmt.Errorf("metric anomalies: %w", err)
	}
	defer rows.Close()
	var out MCPAnomalyScan
	for rows.Next() {
		var n, ord int64
		var p MCPAnomalyPoint
		var z *float64
		if err := rows.Scan(&n, &out.Mean, &out.StdDev, &p.Date, &p.Value, &ord, &z, &p.IsAnomaly, &p.Kind); err != nil {
			return MCPAnomalyScan{}, fmt.Errorf("scan metric anomaly: %w", err)
		}
		if z != nil {
			p.Z = *z
		}
		out.Enough = true
		out.Points = append(out.Points, p)
	}
	return out, rows.Err()
}

// MCPWeek is one ISO week of a weekly summary: the sum for a SUM metric or the
// mean of the days present for an AVG metric, rounded to 2 places.
type MCPWeek struct {
	Week       string
	Value      float64
	DataPoints int
}

// MCPWeeklySummary groups daily points into ISO weeks in first-seen order.
// It returns nil when there are no usable days.
func (s *DB) MCPWeeklySummary(ctx context.Context, isSum bool, points []DataPoint) ([]MCPWeek, error) {
	payload, err := mcpPayload(mcpPointRows("", points))
	if err != nil {
		return nil, fmt.Errorf("weekly payload: %w", err)
	}
	rows, err := s.pool.Query(ctx, dbtmetrics.MCPWeeklySummarySQL(isSum), payload)
	if err != nil {
		return nil, fmt.Errorf("weekly summary: %w", err)
	}
	defer rows.Close()
	var out []MCPWeek
	for rows.Next() {
		var w MCPWeek
		if err := rows.Scan(&w.Week, &w.DataPoints, &w.Value); err != nil {
			return nil, fmt.Errorf("scan weekly summary: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// MCPRecord is the highest and lowest day of a series. Ties resolve to the
// earliest day in the input order. Whether high is good depends on the metric.
type MCPRecord struct {
	MaxValue float64
	MaxDate  string
	MinValue float64
	MinDate  string
}

// MCPPersonalRecord returns the record for a non-empty series. ok is false
// when the series is empty.
func (s *DB) MCPPersonalRecord(ctx context.Context, points []DataPoint) (rec MCPRecord, ok bool, err error) {
	payload, err := mcpPayload(mcpPointRows("", points))
	if err != nil {
		return MCPRecord{}, false, fmt.Errorf("record payload: %w", err)
	}
	err = s.pool.QueryRow(ctx, dbtmetrics.MCPPersonalRecordsSQL(), payload).Scan(
		&rec.MaxValue, &rec.MaxDate, &rec.MinValue, &rec.MinDate,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MCPRecord{}, false, nil
	}
	if err != nil {
		return MCPRecord{}, false, fmt.Errorf("personal records: %w", err)
	}
	return rec, true, nil
}

// MCPDailyAnomalies accepts up to 30 days of prior context before from.
// Insufficient history and constant baselines stay unscored.
func (s *DB) MCPDailyAnomalies(ctx context.Context, points []DataPoint, sigma float64, from string) (MCPAnomalyScan, error) {
	payload, err := mcpPayload(mcpPointRows("", points))
	if err != nil {
		return MCPAnomalyScan{}, err
	}
	rows, err := s.pool.Query(ctx, dbtmetrics.MCPDailyAnomaliesSQL(), payload, sigma, from)
	if err != nil {
		return MCPAnomalyScan{}, err
	}
	defer rows.Close()
	var out MCPAnomalyScan
	for rows.Next() {
		var p MCPAnomalyPoint
		var z *float64
		if err := rows.Scan(&p.Date, &p.Value, &out.Mean, &out.StdDev, &p.BaselineN, &p.Median, &z, &p.IsAnomaly); err != nil {
			return MCPAnomalyScan{}, err
		}
		if z != nil {
			out.Scored++
			p.Z = math.Round(*z*100) / 100
			p.Kind = "high"
			if *z < 0 {
				p.Kind = "low"
			}
		}
		out.Points = append(out.Points, p)
	}
	out.Mean = math.Round(out.Mean*100) / 100
	out.StdDev = math.Round(out.StdDev*100) / 100
	out.Enough = out.Scored > 0
	return out, rows.Err()
}
