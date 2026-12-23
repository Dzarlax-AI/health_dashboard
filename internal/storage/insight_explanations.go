package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Only the private AI input carries these observations. A missing breakdown
// must not invalidate the source score or the rest of the briefing.
func (s *DB) addInsightExplanations(ctx context.Context, snap *health.DailyInsightSnapshot, b *health.BriefingResponse, night health.MorningReportSleep, loc *time.Location) {
	if b == nil || snap == nil || b.Date == "" || b.Date != snap.Date {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var quality, recovery *string
	if night.HasUsableFinalNight(b.Date) && b.SleepQuality != nil && b.SleepQuality.ScorePct != nil {
		if raw, err := json.Marshal(b.SleepQuality); err == nil {
			text := string(raw)
			quality = &text
		}
	}
	if e := b.ReadinessExplanation; e != nil && e.Date == b.Date && e.Reader == "morning" && e.FormulaVersion > 0 &&
		e.Displayed == b.ReadinessDisplayScore && e.RawScore == b.ReadinessRawScore &&
		e.Confidence == b.ReadinessConfidence && e.CapReason == b.ReadinessCapReason &&
		health.VerifyReadinessExplanation(*e) == nil {
		if raw, err := json.Marshal(e); err == nil {
			text := string(raw)
			recovery = &text
		}
	}
	var morning, drain, current, restore *int
	var flags []string
	if bank := b.EnergyBank; bank.SupportsCurrentEnergy(b.Date) && bank.ValueDate == "" && bank.Availability == "final" {
		morning, drain, current, restore = bank.MorningLevel, &bank.DrainSoFar, &bank.Current, bank.RestoreDelta
		flags = append([]string{}, bank.Flags...)
	}
	rows, err := s.pool.Query(ctx, dbtmetrics.InsightScoreFactorsSQL, quality, recovery, morning, drain, current, restore, flags)
	if err == nil {
		var facts []health.DailyInsightNarrativeFact
		for rows.Next() {
			var id, msg string
			if rows.Scan(&id, &msg) != nil {
				break
			}
			domain := ""
			switch id {
			case "sleep_score_factors":
				domain = "sleep"
			case "energy_score_factors":
				domain = "energy"
			case "recovery_score_factors":
				domain = "recovery"
			default:
				continue
			}
			facts = append(facts, explanationFact(id, domain, msg, b.Date))
		}
		rows.Close()
		if rows.Err() == nil {
			snap.ExplanationFacts = append(snap.ExplanationFacts, facts...)
		}
	}
	if night.HasUsableFinalNight(b.Date) && night.Episode != nil && loc != nil {
		if f, ok := s.sleepPhaseReference(ctx, night, loc); ok {
			snap.ExplanationFacts = append(snap.ExplanationFacts, f)
		}
	}
}

func explanationFact(id, domain, msg, date string) health.DailyInsightNarrativeFact {
	return health.DailyInsightNarrativeFact{ID: id, Domain: domain, Window: date, Fresh: true, Authority: "server_derived", Statement: msg, Meaning: "Explanation of recorded measurements or score only, not physiological causation", EvidenceIDs: []string{id}}
}

// sleepPhaseReference is the sleep phase fact of the night: the one the grid
// pass stored for this night version and episode, otherwise computed.
func (s *DB) sleepPhaseReference(ctx context.Context, night health.MorningReportSleep, loc *time.Location) (health.DailyInsightNarrativeFact, bool) {
	var empty health.DailyInsightNarrativeFact
	phase, err := s.readStoredSleepPhase(ctx, night)
	if err != nil {
		return empty, false
	}
	if phase == nil {
		computed, err := s.computeSleepPhase(ctx, night, loc)
		if err != nil {
			return empty, false
		}
		phase = computed
	}
	if phase.ID == "" {
		return empty, false
	}
	fact := explanationFact(phase.ID, "sleep", phase.Statement, night.Date)
	fact.StoryGap = phase.Gap
	return fact, true
}

// readStoredSleepPhase returns the stored phase fact evaluated for exactly the
// episode of night, or nil.
func (s *DB) readStoredSleepPhase(ctx context.Context, night health.MorningReportSleep) (*storedSleepPhase, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `select sleep_phase from grid_daily_nights where date=$1 and sleep_phase is not null
 and episode_key::jsonb->>1=$2 and episode_key::jsonb->>4='final'`, night.Date, night.InputHash).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	phase := &storedSleepPhase{}
	if err := json.Unmarshal(raw, phase); err != nil {
		return nil, err
	}
	want, err := json.Marshal(night.Episode)
	if err != nil {
		return nil, err
	}
	got, err := json.Marshal(phase.Episode)
	if err != nil || string(want) != string(got) {
		return nil, err
	}
	return phase, nil
}

// computeSleepPhase evaluates the sleep phase macro for the episode of night in
// a single bounded batch. Source identifiers stay inside PostgreSQL. Device
// timestamps are parsed with the same parser as the recorded episode.
func (s *DB) computeSleepPhase(ctx context.Context, night health.MorningReportSleep, loc *time.Location) (*storedSleepPhase, error) {
	out := &storedSleepPhase{Episode: night.Episode}
	rows, err := s.pool.Query(ctx, `select m.metric_name,m.date,m.qty from metric_points m
 join ` + leadNightsSQL("$1::text", "$1::text") + ` n on n.wake_date=$1 and m.source=n.source and n.input_hash=$2
 where substring(m.date,1,10) between $3 and $1 and m.quality='ok' and m.qty>0
 and m.metric_name in ('sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake')`, night.Date, night.InputHash, subtractDays(night.Date, 32))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var metrics []string
	var starts []time.Time
	var hours []float64
	for rows.Next() {
		var metric, date string
		var qty float64
		if err := rows.Scan(&metric, &date, &qty); err != nil {
			return nil, err
		}
		ts, e := parseMetricDate(date)
		if e != nil || ts.In(loc).Format("15:04:05") == "00:00:00" {
			continue
		}
		metrics = append(metrics, metric)
		starts = append(starts, ts)
		hours = append(hours, qty)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	episode, err := json.Marshal(night.Episode)
	if err != nil {
		return nil, err
	}
	err = s.pool.QueryRow(ctx, dbtmetrics.InsightSleepStagesSQL(leadNightsSQL("$4::text", "$1::text")), night.Date, night.InputHash, string(episode), subtractDays(night.Date, 30), loc.String(), metrics, starts, hours).Scan(&out.ID, &out.Statement, &out.Gap)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
