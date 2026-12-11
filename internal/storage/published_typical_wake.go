package storage

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// PublishedTypicalWake is the typical wake time of the profile for the day of
// now (in loc), in minutes after local midnight, taken from the published
// insight_day/2, /3, /4, /5 or /6 result (field typical_wake_min, calculated by dbt from the
// receipt's wake_times; Go computes no median).
//
// Which result. The newest published /2, /3, /4, /5 or /6 result of today's decision key. Until
// today's receipt has a published result (it is queued once the morning's
// briefing exists), the newest published /2, /3, /4, /5 or /6 result of yesterday's key stands
// in: its 14-day median differs from today's by at most one day of data. Within
// a day the receipt with the latest capture time wins. A result that is blocked,
// a /1 result (no typical_wake_min), a result without the field (fewer than
// seven wake times) and an out-of-range value are all "not known". Nothing is
// read or invented from older days or from raw sleep points.
//
// ok is false when no such result is published (including a database without
// the decision tables, or with result reads off). TypicalWakeContext then falls
// back to the Go median (GetTypicalWakeTimeContext).
func (s *DB) PublishedTypicalWake(ctx context.Context, now time.Time, loc *time.Location) (minutes int, ok bool) {
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	keys := []string{local.Format(time.DateOnly), local.AddDate(0, 0, -1).Format(time.DateOnly)}
	minutes, ok, err := withPublishedDecision(ctx, s, func(db *DB) (int, bool, error) {
		var value float64
		err := db.pool.QueryRow(ctx, `
			SELECT (r.result->>'typical_wake_min')::float8
			  FROM hdbt_decision_results r
			  JOIN hdbt_decision_inputs i USING (metric,decision_key,input_hash)
			 WHERE r.metric='insight_day' AND r.formula_version IN (2,3,4,5,6) AND r.decision_key = ANY($1)
			   AND r.result->>'schema'='insight_day/'||r.formula_version
			   AND jsonb_typeof(r.result->'typical_wake_min')='number'
			   AND `+decisionPublishedReadPredicate+`
			 ORDER BY r.decision_key DESC, i.captured_at DESC
			 LIMIT 1`, keys).Scan(&value)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		m := int(value)
		if float64(m) != value || m < 0 || m >= 24*60 {
			return 0, false, nil
		}
		return m, true, nil
	})
	if err != nil {
		return 0, false
	}
	return minutes, ok
}

// TypicalWakeContext is the typical wake time of the morning cap: the published
// insight_day/2 value when there is one, otherwise (profiles without decision
// capture, or before the first /2 result) the Go median of GetTypicalWakeTime
// with its sleep-stage fallback, exactly as before. ok is false only when
// neither source knows it.
func (s *DB) TypicalWakeContext(ctx context.Context, now time.Time, loc *time.Location) (hour, minute int, ok bool) {
	if minutes, found := s.PublishedTypicalWake(ctx, now, loc); found {
		return minutes / 60, minutes % 60, true
	}
	return s.GetTypicalWakeTimeContext(ctx, 14, loc)
}
