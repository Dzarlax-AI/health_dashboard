package storage

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/health"
)

// LocalShadowReadiness is the readout served by the private sleep shadow command.
type LocalShadowReadiness struct {
	Date     string `json:"date"`
	RawScore int    `json:"readiness_raw_score"`
	Score    int    `json:"readiness_score"`
	// NoScore marks a day without a score (formula 4); Score is then 0 and must not be shown.
	NoScore      bool                          `json:"readiness_no_score,omitempty"`
	Band         string                        `json:"readiness_band"`
	Serving      *health.ReadinessServingState `json:"readiness_serving"`
	Sleep        *LocalShadowSleep             `json:"sleep"`
	SleepQuality *health.SleepQualityBreakdown `json:"sleep_quality"`
}

// LocalShadowSleep distinguishes an unpublished date (no block) from a
// published date with no night left after a transfer (generation, null values).
type LocalShadowSleep struct {
	Generation  int64    `json:"generation"`
	Candidate   *string  `json:"candidate"`
	Revision    *int64   `json:"revision"`
	Total       *float64 `json:"total_hours"`
	Deep        *float64 `json:"deep_hours"`
	REM         *float64 `json:"rem_hours"`
	Core        *float64 `json:"core_hours"`
	Unspecified *float64 `json:"unspecified_hours"`
	Awake       *float64 `json:"awake_hours"`
	Conflict    *bool    `json:"stage_conflict"`
}

// GetLocalShadowReadiness uses the same readiness solver and safety rules as
// the briefing, with the published shadow sleep block owning covered dates.
// profile is the shadow profile mapped to this DB's schema by the caller.
func (s *DB) GetLocalShadowReadiness(ctx context.Context, profile, date string) (*LocalShadowReadiness, error) {
	if _, inTransaction := s.pool.(*cacheTransaction); inTransaction {
		return s.getLocalShadowReadiness(ctx, profile, date)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	result, err := unit.getLocalShadowReadiness(ctx, profile, date)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *DB) getLocalShadowReadiness(ctx context.Context, profile, date string) (*LocalShadowReadiness, error) {
	if date == "" {
		var latest *string
		err := s.pool.QueryRow(ctx, `
			SELECT greatest(
				(SELECT max(substring(hour,1,10)) FROM hourly_metrics),
				(SELECT max(wake_date)::text FROM sleep_shadow.recalculation WHERE profile=$1))`, profile).
			Scan(&latest)
		if err != nil || latest == nil {
			return nil, err
		}
		date = *latest
	}
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return nil, err
	}
	blocks, baseline, err := s.loadLocalShadowSleep(ctx, profile, date)
	if err != nil {
		return nil, err
	}
	return s.readinessWithSleep(ctx, date, blocks, baseline)
}

func (s *DB) readinessWithSleep(ctx context.Context, date string, blocks map[string]*LocalShadowSleep, baseline sleepBaseline) (*LocalShadowReadiness, error) {
	data := s.rawMetricsFromDailyScores(date)
	if data == nil {
		data = s.rawMetricsFromPoints(date)
	}
	if err := s.applyLocalShadowSleep(ctx, data, blocks); err != nil {
		return nil, err
	}
	endScore := StageTimingsFrom(ctx).Track("readiness_history_score")
	projection, err := s.morningReadinessProjection(ctx, data)
	endScore()
	if err != nil {
		return nil, err
	}
	quality, err := s.dashboardSleepQuality(ctx, data)
	if err != nil {
		return nil, err
	}
	headline, err := s.headlineSQL(ctx, *data, health.GetStrings("en"))
	if err != nil {
		return nil, err
	}
	resp := health.RenderReadinessBriefing(*data, "en", &projection, quality, headline)
	var checkin *health.SubjectiveCheckinSummary
	if row, err := s.GetCanonicalTodayCheckin(date); err == nil && row != nil {
		checkin = &health.SubjectiveCheckinSummary{Status: row.Status, Answer: row.Answer}
	}
	var night *illnessSleepNight
	if block := blocks[date]; block != nil {
		night = &illnessSleepNight{Total: block.Total, Baseline: baseline}
	}
	input, err := s.buildIllnessEvidenceInput(ctx, date, checkin, night)
	if err != nil {
		return nil, err
	}
	resp.IllnessSuspicion, err = s.classifyIllness(ctx, input)
	if err != nil {
		return nil, err
	}
	health.ApplyIllnessSafetyCap(resp, health.GetStrings("en"))
	return &LocalShadowReadiness{
		Date: date, RawScore: resp.ReadinessRawScore, Score: resp.ReadinessDisplayScore, NoScore: !projection.HasScore(),
		Band: resp.ReadinessBand, Serving: resp.ReadinessServing,
		Sleep: blocks[date], SleepQuality: resp.SleepQuality,
	}, nil
}

func (s *DB) loadLocalShadowSleep(ctx context.Context, profile, date string) (map[string]*LocalShadowSleep, sleepBaseline, error) {
	// Read ownership and all sleep fields in the same snapshot. A recalculated
	// date without a daily row owns the absence as well as a published night.
	rows, err := s.pool.Query(ctx, `
		SELECT day::text,r.generation,d.candidate,d.revision,d.sleep_seconds/3600,
		       d.deep_seconds/3600,d.rem_seconds/3600,d.core_seconds/3600,
		       d.unspecified_seconds/3600,d.awake_seconds/3600,d.stage_conflict,h.sleep_total
		FROM (SELECT $2::text::date-i AS day FROM generate_series(0,30) AS days(i)) days
		LEFT JOIN sleep_shadow.recalculation r ON r.wake_date=day AND r.profile=$1
		LEFT JOIN sleep_shadow.daily d USING (profile,wake_date)
		LEFT JOIN daily_scores h ON h.date=day::text
		ORDER BY day DESC`, profile, date)
	return readSleepBlocks(rows, err, date)
}

func readSleepBlocks(rows pgx.Rows, err error, date string) (map[string]*LocalShadowSleep, sleepBaseline, error) {
	if err != nil {
		return nil, sleepBaseline{}, err
	}
	defer rows.Close()
	blocks := make(map[string]*LocalShadowSleep)
	var baseline sleepBaseline
	for rows.Next() {
		var day string
		var generation *int64
		var legacy *float64
		var block LocalShadowSleep
		if err := rows.Scan(&day, &generation, &block.Candidate, &block.Revision, &block.Total,
			&block.Deep, &block.REM, &block.Core, &block.Unspecified, &block.Awake, &block.Conflict, &legacy); err != nil {
			return nil, sleepBaseline{}, err
		}
		value := legacy
		if generation != nil {
			block.Generation = *generation
			blocks[day] = &block
			value = block.Total
		}
		if day != date && value != nil && *value > 0 && isFiniteFloat(*value) {
			baseline.Values = append(baseline.Values, *value)
			baseline.Dates = append(baseline.Dates, day)
			if day > baseline.Newest {
				baseline.Newest = day
			}
		}
	}
	return blocks, baseline, rows.Err()
}

// applyLocalShadowSleep lets the published sleep blocks own their dates in the
// legacy series and in the readiness evidence. The sleep components of the
// evidence come from readiness_evidence_v1.
func (s *DB) applyLocalShadowSleep(ctx context.Context, data *health.RawMetrics, blocks map[string]*LocalShadowSleep) error {
	firstDate := subtractDays(data.LastDate, 29)
	byDate := make(map[string]health.DailyHealthMetrics, len(data.Daily))
	for _, day := range data.Daily {
		byDate[day.Date] = day
	}
	changed := false
	for date, block := range blocks {
		if date < firstDate {
			continue
		}
		day := byDate[date]
		day.Date = date
		day.Sleep, day.Deep, day.REM = block.Total, block.Deep, block.REM
		day.Core, day.Unspecified, day.Awake = block.Core, block.Unspecified, block.Awake
		byDate[date] = day
		changed = true
	}
	if !changed {
		return nil
	}
	data.Daily = data.Daily[:0]
	for _, day := range byDate {
		data.Daily = append(data.Daily, day)
	}
	slices.SortFunc(data.Daily, func(a, b health.DailyHealthMetrics) int {
		return strings.Compare(b.Date, a.Date)
	})
	data.Sleep, data.Deep, data.REM, data.Awake = nil, nil, nil, nil
	nightValues := make(map[string]float64, len(data.NightSleepByDate))
	for _, day := range data.NightSleepByDate {
		if day.Date >= firstDate && day.Date <= data.LastDate {
			nightValues[day.Date] = day.Val
		}
	}
	for _, day := range data.Daily {
		owned := blocks[day.Date] != nil
		appendStage := func(series *[]float64, value *float64) {
			if value != nil && (*value > 0 || (owned && *value == 0)) {
				*series = append(*series, *value)
			}
		}
		appendStage(&data.Sleep, day.Sleep)
		appendStage(&data.Deep, day.Deep)
		appendStage(&data.REM, day.REM)
		appendStage(&data.Awake, day.Awake)
		_, hasLegacyNight := nightValues[day.Date]
		if owned || !hasLegacyNight {
			if day.Sleep != nil && (*day.Sleep > 0 || (owned && *day.Sleep == 0)) {
				nightValues[day.Date] = *day.Sleep
			} else {
				delete(nightValues, day.Date)
			}
		}
	}
	nights := make([]health.DatedSample, 0, len(nightValues))
	for date, value := range nightValues {
		nights = append(nights, health.DatedSample{Date: date, Val: value})
	}
	slices.SortFunc(nights, func(a, b health.DatedSample) int { return strings.Compare(b.Date, a.Date) })
	data.NightSleep = datedValues(nights)
	block := blocks[data.LastDate]
	if block == nil {
		return nil
	}
	// Today's missing values cannot promote yesterday into the acute slot.
	if block.Total == nil {
		data.Sleep, data.NightSleep = nil, nil
	}
	if block.Awake == nil {
		data.Awake = nil
	}
	data.SleepStagesDateAligned = true
	sleepEvidence, err := s.shadowSleepEvidence(ctx, data.LastDate, block)
	if err != nil {
		return err
	}
	e := data.ReadinessEvidence
	e.SleepDuration, e.SleepDeep, e.SleepREM = sleepEvidence.SleepDuration, sleepEvidence.SleepDeep, sleepEvidence.SleepREM
	e.SleepCore, e.SleepAwake, e.SleepQuality = sleepEvidence.SleepCore, sleepEvidence.SleepAwake, sleepEvidence.SleepQuality
	return nil
}

// sleepBaseline is the prior-night sleep-total history, the day of each
// value and the date of its newest contributing night.
type sleepBaseline struct {
	Values []float64
	Dates  []string // the day of each value; illness_channels_v1 enforces freshness from them
	Newest string
}
