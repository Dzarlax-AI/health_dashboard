package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"health-receiver/internal/health"
)

// gridReadinessRuleVersion identifies how grid_daily_readiness rows are built:
// the morning reader's input of each day (rawMetricsFromDailyScoresContext, the
// same assembly the briefing scores) evaluated by the readiness macro of
// ScoreVersion. Bump it when the assembly changes; a formula change is covered
// by ScoreVersion in the grid identity.
const gridReadinessRuleVersion = 1

// gridReadinessWriteEnabled lets tests build the grid without the readiness and
// illness layer (it reads the whole 30-day morning window per date).
var gridReadinessWriteEnabled = true

// gridReadinessIdentityText is the readiness and illness part of the grid phase
// identity. Rules 1 to 3 had neither and keep their exact text.
func gridReadinessIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 4 {
		return ""
	}
	return fmt.Sprintf("\nreadiness=%d\nreadiness_formula=%d\nillness=%d",
		gridReadinessRuleVersion, ScoreVersion, IllnessDailyRuleVersion)
}

// rebuildGridReadiness writes the morning readiness (grid_daily_readiness) and
// the illness signal (grid_daily_illness) of every date of from..to up to today,
// inside the grid transaction. Each date reads its own 30-day morning window, as
// the briefing does, so a stored row equals what the briefing scores for that
// date. Today's rows are provisional and are rewritten by every pass.
func (s *DB) rebuildGridReadiness(ctx context.Context, from, to string) error {
	between := "date between " + sqlTextLiteral(from) + " and " + sqlTextLiteral(to)
	for _, table := range []string{"grid_daily_readiness", "grid_daily_illness"} {
		if _, err := s.pool.Exec(ctx, "delete from "+table+" where "+between); err != nil {
			return fmt.Errorf("grid clear %s: %w", table, err)
		}
	}
	if !gridReadinessWriteEnabled {
		return nil
	}
	today := s.TodayContext(ctx)
	last := to
	if last > today {
		last = today
	}
	for d := from; d <= last; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.storeGridIllness(ctx, d); err != nil {
			return fmt.Errorf("grid illness %s: %w", d, err)
		}
		if err := s.storeGridReadiness(ctx, d, d >= today); err != nil {
			return fmt.Errorf("grid readiness %s: %w", d, err)
		}
		next, err := addDay(d)
		if err != nil {
			return err
		}
		d = next
	}
	return nil
}

// storeGridIllness stores the illness signal of date; a date the classifier has
// no result for keeps no row.
func (s *DB) storeGridIllness(ctx context.Context, date string) error {
	err := s.storeIllnessDay(ctx, date)
	if errors.Is(err, errNoIllnessResult) {
		return nil
	}
	return err
}

func (s *DB) storeGridReadiness(ctx context.Context, date string, provisional bool) error {
	data, err := s.rawMetricsFromDailyScoresContext(ctx, date, true)
	if err != nil {
		return err
	}
	if data == nil {
		data = s.rawMetricsFromPointsContext(ctx, date)
	}
	if data == nil {
		return nil // no measurement in the window: no readiness for this date
	}
	in := morningReadinessInput(data)
	// The grid keeps its own receipt (the row) and journals no decision, as the
	// other grid layers: the macro is evaluated directly, never a publication.
	inputs := []readinessScoreInput{in}
	payload, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	scores, err := s.evaluateReadinessScores(ctx, "morning", inputs, payload, false)
	if err != nil {
		return err
	}
	p := scores[0]
	receipt, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var raw, display *int16
	if p.HasScore() {
		r, d := int16(p.RawScore), int16(p.DisplayScore)
		raw, display = &r, &d
	}
	var weight *float64
	if p.PresentWeight > 0 {
		w := p.PresentWeight
		weight = &w
	}
	components := p.ComponentsPresent
	if components == nil {
		components = []string{}
	}
	nightHR, nightHRV := nightValueOn(in.NightHR, date), nightValueOn(in.NightHRV, date)
	var quality *string
	if in.NightHRVQuality != "" {
		q := in.NightHRVQuality
		quality = &q
	}
	latestHR, err := latestNightJSON(in.LatestNightHR)
	if err != nil {
		return err
	}
	latestHRV, err := latestNightJSON(in.LatestNightHRV)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `insert into grid_daily_readiness (date, raw_score, display_score, status, confidence,
		cap_reason, present_weight, components, night_hr, night_hrv, night_hrv_quality, latest_night_hr,
		latest_night_hrv, receipt, formula_version, rule_version, provisional, computed_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,now())`,
		date, raw, display, p.Status, p.Confidence, p.CapReason, weight, components, nightHR, nightHRV, quality,
		latestHR, latestHRV, json.RawMessage(receipt), readinessFormula([]readinessScoreInput{in}),
		gridReadinessRuleVersion, provisional)
	return err
}

// nightValueOn is the night value of the night that woke on date, if the series has it.
func nightValueOn(series []health.NightValue, date string) *float64 {
	for _, n := range series {
		if n.Date == date {
			v := n.Value
			return &v
		}
	}
	return nil
}

// latestNightJSON is the display-only latest night as stored JSON (nil: none).
func latestNightJSON(n *health.LatestNight) (any, error) {
	if n == nil {
		return nil, nil
	}
	b, err := json.Marshal(map[string]any{"value": n.Value, "date": n.Date, "n": n.N, "source": n.Source})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}
