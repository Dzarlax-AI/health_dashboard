package storage

import (
	"context"
	"encoding/json"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// readinessBaselineState is one row of readiness_baseline_state_v1.
type readinessBaselineState struct {
	Key   string `json:"key"`
	State string `json:"state"`
	N     int    `json:"n"`
}

// The relations of readiness_top_movers_v1 and readiness_baseline_state_v1,
// each read from one JSON parameter.
const (
	readinessTopMoversFrom = `(select * from jsonb_to_recordset($1::jsonb) as x(name text, pos int, kind text, key text, delta_points float8, note text))`
	readinessBaselineFrom  = `(select * from jsonb_to_recordset($1::jsonb) as x(pos int, key text, total int, spread float8))`
)

type topMoverRow struct {
	Name        string  `json:"name"`
	Pos         int     `json:"pos"`
	Kind        string  `json:"kind"`
	Key         string  `json:"key"`
	DeltaPoints float64 `json:"delta_points"`
	Note        *string `json:"note"`
}

type baselineStateRow struct {
	Pos    int      `json:"pos"`
	Key    string   `json:"key"`
	Total  int      `json:"total"`
	Spread *float64 `json:"spread"`
}

// readReadinessTopMovers returns the movers the explanation shows (the three
// largest and a residual of at least half a point) of both comparisons. The
// selection is made by readiness_top_movers_v1.
func (s *DB) readReadinessTopMovers(ctx context.Context, previous, baseline []health.ExplanationMover) (topPrevious, topBaseline []health.ExplanationMover, err error) {
	rows := []topMoverRow{}
	for _, c := range []struct {
		name string
		list []health.ExplanationMover
	}{{"previous", previous}, {"baseline", baseline}} {
		for i, m := range c.list {
			r := topMoverRow{c.name, i, m.Kind, m.Key, m.DeltaPoints, nil}
			if m.Note != "" {
				note := m.Note
				r.Note = &note
			}
			rows = append(rows, r)
		}
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, nil, err
	}
	var out string
	if err := s.pool.QueryRow(ctx, dbtmetrics.ReadinessTopMoversSQL(readinessTopMoversFrom), json.RawMessage(payload)).Scan(&out); err != nil {
		return nil, nil, err
	}
	var decoded struct {
		Previous []health.ExplanationMover `json:"previous"`
		Baseline []health.ExplanationMover `json:"baseline"`
	}
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		return nil, nil, err
	}
	return decoded.Previous, decoded.Baseline, nil
}

// readReadinessBaselineStates classifies the baselines of hrv, rhr and sleep
// with readiness_baseline_state_v1: totals are the observation counts, spreads
// the baseline spreads.
func (s *DB) readReadinessBaselineStates(ctx context.Context, totals [3]int, spreads [3]*float64) ([]readinessBaselineState, error) {
	keys := [3]string{"hrv", "rhr", "sleep"}
	rows := make([]baselineStateRow, 3)
	for i := range keys {
		rows[i] = baselineStateRow{i, keys[i], totals[i], spreads[i]}
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	var out string
	if err := s.pool.QueryRow(ctx, dbtmetrics.ReadinessBaselineStateSQL(readinessBaselineFrom), json.RawMessage(payload)).Scan(&out); err != nil {
		return nil, err
	}
	var states []readinessBaselineState
	if err := json.Unmarshal([]byte(out), &states); err != nil {
		return nil, err
	}
	if len(states) != len(keys) {
		return nil, fmt.Errorf("baseline states: %d of %d", len(states), len(keys))
	}
	return states, nil
}

const readinessBaselineV2From = `(select * from jsonb_to_recordset($1::jsonb) as x(pos int, key text, baseline_n int, min_n int, spread float8))`

type baselineStateRowV2 struct {
	Pos       int      `json:"pos"`
	Key       string   `json:"key"`
	BaselineN int      `json:"baseline_n"`
	MinN      int      `json:"min_n"`
	Spread    *float64 `json:"spread"`
}

// readReadinessBaselineStatesV2 classifies the baselines of formula 5 by calendar window with
// readiness_baseline_state_v2: baselineN counts the baseline window (nights dated D-29..D-7 of the
// cohort for hrv and rhr, 7 nights at least; the positional sleep series, 2 at least).
func (s *DB) readReadinessBaselineStatesV2(ctx context.Context, baselineN [3]int, spreads [3]*float64) ([]readinessBaselineState, error) {
	keys := [3]string{"hrv", "rhr", "sleep"}
	minN := [3]int{7, 7, 2}
	rows := make([]baselineStateRowV2, 3)
	for i := range keys {
		rows[i] = baselineStateRowV2{i, keys[i], baselineN[i], minN[i], spreads[i]}
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	var out string
	if err := s.pool.QueryRow(ctx, dbtmetrics.ReadinessBaselineStateV2SQL(readinessBaselineV2From), json.RawMessage(payload)).Scan(&out); err != nil {
		return nil, err
	}
	var states []readinessBaselineState
	if err := json.Unmarshal([]byte(out), &states); err != nil {
		return nil, err
	}
	if len(states) != len(keys) {
		return nil, fmt.Errorf("baseline states: %d of %d", len(states), len(keys))
	}
	return states, nil
}

// readReadinessExplanationDecisions fills the movers to show and the baseline
// states of calc from their macros.
func (s *DB) readReadinessExplanationDecisions(ctx context.Context, in readinessScoreInput, r readinessMacroRow, calc *readinessExplanationCalc) error {
	var err error
	calc.TopMoversVsPreviousDay, calc.TopMoversVsBaseline, err = s.readReadinessTopMovers(ctx, calc.MoversVsPreviousDay, calc.MoversVsBaseline)
	if err != nil {
		return err
	}
	if in.NightMode {
		calc.BaselineStates, err = s.readReadinessBaselineStatesV2(ctx,
			[3]int{int(r.HRVBaselineN), int(r.RHRBaselineN), int(r.SleepBaselineN)}, [3]*float64{nightHRVSpread(r), nightRHRSpread(r), r.SleepSD})
		return err
	}
	calc.BaselineStates, err = s.readReadinessBaselineStates(ctx,
		[3]int{len(in.HRV), int(r.RHRN), int(r.SleepN)}, [3]*float64{r.HRVBaseSD, r.RHRSD, r.SleepSD})
	return err
}

// Formula 7 night baselines judge with a floored spread (health.BuildNightBaseline): heart rate max(SD, 1 bpm),
// HRV max(SD ln, ln 1.05). The explanation classifies and shows that effective spread, so a flat baseline is
// valid with the floor, as in the score and the monitor, not zero_spread. HRV is shown in ms: the floor is its
// ms equivalent at the center, center * (1.05 - 1).
func nightRHRSpread(r readinessMacroRow) *float64 {
	if r.RHRSD == nil {
		return nil
	}
	v := max(*r.RHRSD, 1.0)
	return &v
}

func nightHRVSpread(r readinessMacroRow) *float64 {
	if r.HRVBaseSD == nil || r.HRVBaseMean == nil {
		return r.HRVBaseSD
	}
	v := max(*r.HRVBaseSD, *r.HRVBaseMean*0.05)
	return &v
}
