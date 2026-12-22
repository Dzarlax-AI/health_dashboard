package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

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
	for _, table := range []string{"grid_daily_readiness", "grid_daily_illness", "grid_daily_guidance", "grid_daily_inputs", "grid_daily_nights"} {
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
	if from > last {
		return nil
	}
	ctx, err := s.withGridNightBatch(ctx, from, last)
	if err != nil {
		return fmt.Errorf("grid night batch: %w", err)
	}
	ctx = s.withGridPointsBatch(ctx, from, last)
	// 6h. The night values, baselines and points of the monitor (rule 9).
	if err := s.rebuildGridNights(ctx, from, last, today); err != nil {
		return err
	}
	// 6v. The raw-table inputs of the briefing window (rule 8).
	inputs, err := s.readGridInputsRange(ctx, from, last)
	if err != nil {
		return err
	}
	for d := from; d <= last; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.storeGridIllness(ctx, d); err != nil {
			return fmt.Errorf("grid illness %s: %w", d, err)
		}
		dayCtx, err := s.storeGridInputsDay(ctx, inputs, d, d >= today)
		if err != nil {
			return err
		}
		data, err := s.storeGridReadiness(dayCtx, d, d >= today)
		if err != nil {
			return fmt.Errorf("grid readiness %s: %w", d, err)
		}
		// 6g. The briefing results of the same window (rule 7).
		if data != nil {
			if err := s.storeGridGuidance(ctx, data, d >= today); err != nil {
				return fmt.Errorf("grid guidance %s: %w", d, err)
			}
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

// storeGridReadiness writes the readiness row of date and returns its morning
// window (nil: no measurement in the window, no row).
func (s *DB) storeGridReadiness(ctx context.Context, date string, provisional bool) (*health.RawMetrics, error) {
	data, err := s.rawMetricsFromDailyScoresContext(ctx, date, true)
	if err != nil {
		return nil, err
	}
	if data == nil {
		data = s.rawMetricsFromPointsContext(ctx, date)
	}
	if data == nil {
		return nil, nil // no measurement in the window: no readiness for this date
	}
	in := morningReadinessInput(data)
	// The grid keeps its own receipt (the row) and journals no decision, as the
	// other grid layers: the macro is evaluated directly, never a publication.
	inputs := []readinessScoreInput{in}
	payload, err := json.Marshal(inputs)
	if err != nil {
		return nil, err
	}
	scores, err := s.evaluateReadinessScores(ctx, "morning", inputs, payload, false)
	if err != nil {
		return nil, err
	}
	p := scores[0]
	receipt, err := json.Marshal(in)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	latestHRV, err := latestNightJSON(in.LatestNightHRV)
	if err != nil {
		return nil, err
	}
	_, err = s.pool.Exec(ctx, `insert into grid_daily_readiness (date, raw_score, display_score, status, confidence,
		cap_reason, present_weight, components, night_hr, night_hrv, night_hrv_quality, latest_night_hr,
		latest_night_hrv, receipt, formula_version, rule_version, provisional, computed_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,now())`,
		date, raw, display, p.Status, p.Confidence, p.CapReason, weight, components, nightHR, nightHRV, quality,
		latestHR, latestHRV, json.RawMessage(receipt), readinessFormula([]readinessScoreInput{in}),
		gridReadinessRuleVersion, provisional)
	if err != nil {
		return nil, err
	}
	return data, nil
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

// gridNightBatch holds the nights of one wide read for the grid readiness pass:
// readinessNights answers every window inside [from, to] from it instead of
// reading the database again, so the 30-night window and the latest-night search
// of each date share one read. It also keeps the illness heart-rate load of each
// date once computed, so the four-day load window of neighbouring dates is not
// recomputed (the load reads only inputs the pass has finished writing).
type gridNightBatch struct {
	db       *DB
	from, to string
	nights   map[string]*readinessNightRow

	loadMu sync.Mutex
	loads  map[string]illnessLoad

	// Stage 6д: the per-date illness facts that neighbouring dates re-read
	// (D-1 and D-2 channel rows, the activity of strong load days). Each
	// depends on its own date's data only, which the pass has finished
	// writing, so the memo returns exactly what a fresh read would.
	memoMu   sync.Mutex
	channels map[string]illnessDayChannels
	activity map[string]illnessDayActivity
	windows  map[string]awakeWindowHours
	// evals holds the results of the formulas over inputs without a dated
	// observation (grid_points_batch.go).
	evals map[string]any
}

// illnessDayChannels is the respiratory, temperature and SpO2 channel rows of
// one date (the night rows come from the night series of each evaluation).
type illnessDayChannels struct{ resp, temp, spo2 illnessChannelRow }

// illnessDayActivity is the steps and calories of one date and their bases.
type illnessDayActivity struct {
	steps, cal         *float64
	stepsBase, calBase float64
}

func (b *gridNightBatch) dayChannels(date string, compute func() illnessDayChannels) illnessDayChannels {
	b.memoMu.Lock()
	defer b.memoMu.Unlock()
	if v, ok := b.channels[date]; ok {
		return v
	}
	v := compute()
	if b.channels == nil {
		b.channels = map[string]illnessDayChannels{}
	}
	b.channels[date] = v
	return v
}

func (b *gridNightBatch) dayActivity(date string, compute func() illnessDayActivity) illnessDayActivity {
	b.memoMu.Lock()
	defer b.memoMu.Unlock()
	if v, ok := b.activity[date]; ok {
		return v
	}
	v := compute()
	if b.activity == nil {
		b.activity = map[string]illnessDayActivity{}
	}
	b.activity[date] = v
	return v
}

// gridIllnessMemoDisabled turns the stage 6д memos off (parity tests only).
var gridIllnessMemoDisabled bool

// gridBatchFor is the pass batch of ctx when it belongs to db.
func gridBatchFor(ctx context.Context, db *DB) *gridNightBatch {
	b, _ := ctx.Value(gridNightBatchKey{}).(*gridNightBatch)
	if b == nil || b.db != db || gridIllnessMemoDisabled {
		return nil
	}
	return b
}

// load returns the illness heart-rate load of date, computing it once per pass.
func (b *gridNightBatch) load(date string, compute func() illnessLoad) illnessLoad {
	b.loadMu.Lock()
	if v, ok := b.loads[date]; ok {
		b.loadMu.Unlock()
		return v
	}
	b.loadMu.Unlock()
	v := compute()
	b.loadMu.Lock()
	if b.loads == nil {
		b.loads = map[string]illnessLoad{}
	}
	b.loads[date] = v
	b.loadMu.Unlock()
	return v
}

type gridNightBatchKey struct{}

func (b *gridNightBatch) window(from, to string) map[string]*readinessNightRow {
	return nightsBetween(b.nights, from, to)
}

func nightsBetween(nights map[string]*readinessNightRow, from, to string) map[string]*readinessNightRow {
	out := make(map[string]*readinessNightRow)
	for d, n := range nights {
		if d >= from && d <= to {
			out[d] = n
		}
	}
	return out
}

// gridNightBatchLeadDays reaches back far enough for every read a date of the
// range makes: the 30-night window and the latest-night search (up to
// readinessNightLatestReachDays back, in chunks of 60 nights).
const gridNightBatchLeadDays = readinessNightLatestReachDays + 60

func (s *DB) withGridNightBatch(ctx context.Context, from, to string) (context.Context, error) {
	// A short range (the routine yesterday+today pass) reads its own windows:
	// the shared read reaches back gridNightBatchLeadDays and only pays off
	// over many dates.
	if !gridNightBatchEnabled || daysBetween(from, to) < gridNightBatchMinDays {
		return ctx, nil
	}
	lo := subtractDays(from, gridNightBatchLeadDays)
	nights, err := s.readinessNights(ctx, lo, to)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, gridNightBatchKey{}, &gridNightBatch{db: s, from: lo, to: to, nights: nights}), nil
}

// gridNightBatchEnabled switches the shared night read (step 1b); off, every
// date reads its own windows as the briefing does.
var gridNightBatchEnabled = true

// gridNightBatchMinDays is the fewest dates of a range
// that takes the shared night read.
const gridNightBatchMinDays = 14
