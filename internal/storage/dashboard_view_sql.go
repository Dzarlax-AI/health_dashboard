package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

var activityVsUsualSQL = `with inputs as (
    select i."Date" as date,i."Qty" as qty
    from jsonb_to_recordset($1::jsonb) as i("Date" text,"Qty" float8)
), r as (` + dbtmetrics.ActivityVsUsualSQL("inputs") + `)
select value,baseline_avg,baseline_days,pct_of_usual,progress_pct,date from r where pct_of_usual is not null`

var activityThroughHourSQL = `with step_rows as (
    select i."Date" as hour,i."Qty" as qty
    from jsonb_to_recordset($1::jsonb) as i("Date" text,"Qty" float8)
), inputs as (` + dbtmetrics.ActivityStepWindowSQL("step_rows", "$2::text") + `),
r as (` + dbtmetrics.ActivityVsUsualSQL("inputs") + `)
select value,baseline_avg,baseline_days,pct_of_usual,progress_pct,date from r where pct_of_usual is not null`

// StepActivityComparison keeps the daily reader for completed dates and compares
// today's steps with past steps through the same observed wall hour.
func (s *DB) StepActivityComparison(ctx context.Context, today time.Time) (*health.ActivityVsUsual, error) {
	comparison, _, err := s.StepActivityComparisonWindow(ctx, today)
	return comparison, err
}

// StepActivityComparisonWindow also returns the last observed wall hour used
// by the dbt cutoff. A completed-day comparison has no hour label.
func (s *DB) StepActivityComparisonWindow(ctx context.Context, today time.Time) (*health.ActivityVsUsual, string, error) {
	day := today.Format(time.DateOnly)
	from := today.AddDate(0, 0, -89).Format(time.DateOnly)
	end := day + " 23:59:59"
	hours, err := s.MetricDataForContractContext(ctx, "step_count", from, end, "hour", "SUM", false)
	if err != nil || len(hours) == 0 {
		return nil, "", err
	}
	if len(hours[len(hours)-1].Date) >= 13 && hours[len(hours)-1].Date[:10] == day {
		comparison, err := s.activityComparison(ctx, hours, day)
		return comparison, hours[len(hours)-1].Date[11:13], err
	}
	// Exclude today even if a concurrent sync arrives between the two reads.
	previous := today.AddDate(0, 0, -1).Format(time.DateOnly)
	points, err := s.MetricDataForContractContext(ctx, "step_count", from, previous+" 23:59:59", "day", "SUM", false)
	if err != nil {
		return nil, "", err
	}
	comparison, err := s.ActivityVsUsual(ctx, points)
	return comparison, "", err
}

// ActivityVsUsual runs the dbt percent-of-usual macro over a daily series. It
// returns nil when the series is too short or the baseline is not positive.
func (s *DB) ActivityVsUsual(ctx context.Context, points []DataPoint) (*health.ActivityVsUsual, error) {
	return s.activityComparison(ctx, points, "")
}

func (s *DB) activityComparison(ctx context.Context, points []DataPoint, today string) (*health.ActivityVsUsual, error) {
	type row struct {
		Date string
		Qty  float64
	}
	rows := make([]row, 0, len(points))
	for _, p := range points {
		if math.IsNaN(p.Qty) || math.IsInf(p.Qty, 0) {
			continue
		}
		d := p.Date
		if today == "" && len(d) > 10 {
			d = d[:10]
		}
		rows = append(rows, row{Date: d, Qty: p.Qty})
	}
	if len(rows) < 11 {
		return nil, nil
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, fmt.Errorf("marshal activity inputs: %w", err)
	}
	var out health.ActivityVsUsual
	query, args := activityVsUsualSQL, []any{json.RawMessage(payload)}
	if today != "" {
		query = activityThroughHourSQL
		args = append(args, today)
	}
	err = s.pool.QueryRow(ctx, query, args...).
		Scan(&out.Value, &out.BaselineAvg, &out.BaselineDays, &out.PctOfUsual, &out.ProgressPct, &out.Date)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("activity vs usual: %w", err)
	}
	return &out, nil
}

// SleepTileInput carries the facts the sleep tile macro chooses between.
type SleepTileInput struct {
	ScorePct   *float64
	Confidence string
	ScoreDate  string
	NightHours *float64
	NightDate  string
}

var sleepTileSQL = `with inputs as (
    select $1::numeric as score_pct,$2::text as confidence,$3::text as score_date,$4::float8 as night_hours,$5::text as night_date
), r as (` + dbtmetrics.SleepTileSQL("inputs") + `)
select mode,coalesce(value,0),coalesce(date,'') from r`

// SleepTile runs the dbt sleep tile macro.
func (s *DB) SleepTile(ctx context.Context, in SleepTileInput) (*health.SleepTile, error) {
	var out health.SleepTile
	if err := s.pool.QueryRow(ctx, sleepTileSQL, in.ScorePct, in.Confidence, in.ScoreDate, in.NightHours, in.NightDate).
		Scan(&out.Mode, &out.Value, &out.Date); err != nil {
		return nil, fmt.Errorf("sleep tile: %w", err)
	}
	return &out, nil
}

// dashboardCardInput is one requested card of the dashboard snapshot query.
type dashboardCardInput struct {
	Ord           int      `json:"Ord"`
	Metric        string   `json:"Metric"`
	Today         string   `json:"Today"`
	Previous      *string  `json:"Previous"`
	Measured      *float64 `json:"Measured"`
	PreviousValue float64  `json:"PreviousValue"`
	CarryDate     *string  `json:"CarryDate"`
	CarryValue    *float64 `json:"CarryValue"`
}

var dashboardCardCarrySQL = `with inputs as (
    select i."Ord" as ord,i."Metric" as metric,i."Today" as today,i."Previous" as previous,
           i."Measured" as measured,i."PreviousValue" as previous_value,
           i."CarryDate" as carry_date,i."CarryValue" as carry_value
    from jsonb_to_recordset($1::jsonb) as i("Ord" int,"Metric" text,"Today" text,"Previous" text,"Measured" float8,"PreviousValue" float8,"CarryDate" text,"CarryValue" float8)
), r as (` + dbtmetrics.DashboardCardCarrySQL("inputs") + `)
select metric,value,prev,date from r order by ord`

// carryDashboardCards applies the dbt carry-forward rule to the snapshot rows.
func (s *DB) carryDashboardCards(ctx context.Context, in []dashboardCardInput) ([]CardData, error) {
	if len(in) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("marshal dashboard cards: %w", err)
	}
	rows, err := s.pool.Query(ctx, dashboardCardCarrySQL, json.RawMessage(payload))
	if err != nil {
		return nil, fmt.Errorf("carry dashboard cards: %w", err)
	}
	defer rows.Close()
	var out []CardData
	for rows.Next() {
		var c CardData
		if err := rows.Scan(&c.Metric, &c.Value, &c.Prev, &c.Date); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
