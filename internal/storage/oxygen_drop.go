package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// OxygenDropNudge marks a stored message about a drop of blood oxygen. Its delivery
// key starts with the same word, which keeps it out of the shared daytime budget.
const OxygenDropNudge = "oxygen_drop"

// Levels of oxygen_drop_v1.
const (
	OxygenDropHeld   = "held"
	OxygenDropSingle = "single"
)

// oxygenDropSpan is how far back a drop is still worth a message: a night reaches the
// server in the morning, older readings arrive with a history upload.
const oxygenDropSpan = 24 * time.Hour

// OxygenDrop is one row of oxygen_drop_v1. Kind and OtherKind are device kinds.
type OxygenDrop struct {
	Source   string
	Level    string
	Kind     string
	From, To time.Time
	FromQty  float64
	ToQty    float64
	// Recovered is the last reading before the drop that was not low; zero when the
	// looked-at span has none.
	Recovered time.Time
	OtherKind string
	OtherQty  *float64
}

// Low is the lowest reading of the drop.
func (d OxygenDrop) Low() float64 { return min(d.FromQty, d.ToQty) }

// OxygenDrops lists the drops of the last day, oldest first. A reading the outlier
// sweep suspects still counts: a real drop looks like an outlier.
func (s *DB) OxygenDrops(ctx context.Context, now time.Time) ([]OxygenDrop, error) {
	rows, err := s.pool.Query(ctx, `with points as (
		select source, qty, `+metricInstantSQL("date")+` at time zone 'UTC' as at
		  from metric_points
		 where metric_name = 'blood_oxygen_saturation' and quality in ('ok','suspect')
		   and substring(date,1,10) between $1 and $2
	), oxygen_samples as (select * from points where at > $3::timestamptz and at <= $4::timestamptz)
	select level, source, from_at, to_at, from_qty, to_qty, recovered_at, coalesce(other_source,''), other_qty from (`+dbtmetrics.OxygenDropSQL+`) d`,
		now.Add(-oxygenDropSpan).UTC().AddDate(0, 0, -1).Format(time.DateOnly), now.UTC().AddDate(0, 0, 1).Format(time.DateOnly), now.Add(-oxygenDropSpan), now)
	if err != nil {
		return nil, fmt.Errorf("oxygen drops: %w", err)
	}
	defer rows.Close()
	var out []OxygenDrop
	var sources [][2]string
	for rows.Next() {
		var d OxygenDrop
		var source, other string
		var recovered *time.Time
		if err := rows.Scan(&d.Level, &source, &d.From, &d.To, &d.FromQty, &d.ToQty, &recovered, &other, &d.OtherQty); err != nil {
			return nil, fmt.Errorf("oxygen drops: %w", err)
		}
		if recovered != nil {
			d.Recovered = *recovered
		}
		out, sources = append(out, d), append(sources, [2]string{source, other})
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return nil, err
	}
	rows.Close()
	kinds, err := loadSourceKinds(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Source, out[i].Kind = sources[i][0], kinds.of(sources[i][0])
		if sources[i][1] != "" {
			out[i].OtherKind = kinds.of(sources[i][1])
		}
	}
	return out, nil
}

// OxygenDropTold is one drop a published message covered.
type OxygenDropTold struct {
	Level string    `json:"level"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
}

// OxygenDropsTold lists the drops of the messages published since.
func (s *DB) OxygenDropsTold(ctx context.Context, since time.Time) ([]OxygenDropTold, error) {
	rows, err := s.pool.Query(ctx, `select context->'oxygen_drops' from report_history
		where fallback_reason = $1 and not is_preview and prepared_at >= $2 and context ? 'oxygen_drops'`, OxygenDropNudge, since)
	if err != nil {
		return nil, fmt.Errorf("told oxygen drops: %w", err)
	}
	defer rows.Close()
	var out []OxygenDropTold
	for rows.Next() {
		var raw json.RawMessage
		var told []OxygenDropTold
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("told oxygen drops: %w", err)
		}
		if err := json.Unmarshal(raw, &told); err != nil {
			return nil, fmt.Errorf("told oxygen drops: %w", err)
		}
		out = append(out, told...)
	}
	return out, rows.Err()
}

// oxygenLowLevel judges the low readings of date against the usual share of the same
// device (oxygen_low_level_v1).
func (s *DB) oxygenLowLevel(ctx context.Context, date string) (*string, error) {
	var level string
	err := s.pool.QueryRow(ctx, `with oxygen_samples as (
		select source, qty, quality, substring(date,1,10) as day from metric_points
		 where metric_name = 'blood_oxygen_saturation' and substring(date,1,10) between $2 and $1
	) select level from (`+dbtmetrics.OxygenLowLevelSQL("$1")+`) judged`, date, subtractDays(date, 30)).Scan(&level)
	if err != nil {
		return nil, fmt.Errorf("oxygen low level: %w", err)
	}
	return &level, nil
}
