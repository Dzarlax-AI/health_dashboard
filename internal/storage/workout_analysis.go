package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

// One closed set of measured facts per session. Never send the routing key,
// source name, location, or a moving relative date to the author or reviewer.
func (w session) analysisInput(lang string) health.AIInsightInput {
	fact := w.fact
	fact.Window = "single_session"
	fact.Meaning = "completed_session_only"
	fact.Statement = w.card.Sport + " · " + w.card.Duration
	fact.DisplayValues = []string{w.card.Duration}
	for _, m := range append(append([]health.WorkoutMetric{}, w.card.Metrics...), w.card.Zones...) {
		fact.Statement += ". " + m.Label + " " + m.Value
		fact.DisplayValues = append(fact.DisplayValues, m.Value)
	}
	if w.card.Comparison != "" {
		fact.Statement += ". " + w.card.Comparison
		fact.DisplayValues = append(fact.DisplayValues, w.fact.DisplayValues[len(w.fact.DisplayValues)-1])
	}
	return health.AIInsightInput{Version: health.AIInsightInputVersion, Date: w.card.Date, Locale: lang, Slot: "overall", Facts: []health.DailyInsightNarrativeFact{fact}}
}

func (w session) cacheIdentity(lang, fp string) (string, string) {
	return "WORKOUT:" + w.card.ID, fmt.Sprintf("%x", sha256.Sum256([]byte(fp+":"+health.AIInsightInputHash(w.analysisInput(lang)))))
}

func (s *DB) ActivityWorkouts(ctx context.Context, lang string, days int, now time.Time, cfg AIConfig) (*health.WorkoutFeed, error) {
	date := now.In(s.reportTZLocationContext(ctx)).Format(time.DateOnly)
	sessions, err := s.sessions(ctx, date, lang, now, min(90, max(1, days)), 100)
	if err != nil {
		return nil, err
	}
	i := map[string]int{"ru": 1, "sr": 2}[lang]
	feed := &health.WorkoutFeed{Title: [3]string{"Workouts", "Тренировки", "Treninzi"}[i], Empty: [3]string{"No completed workouts recorded for this period.", "За этот период нет записей о завершённых тренировках.", "Nema zabeleženih završenih treninga za ovaj period."}[i], Sessions: make([]health.WorkoutCard, len(sessions))}
	for j, w := range sessions {
		feed.Sessions[j] = w.card
	}
	if len(sessions) == 0 || !TodayAIInsightGenerationEnabled(s, cfg) {
		return feed, nil
	}
	fp := AIInsightGenerationFingerprint(cfg, lang)
	keys := make([]string, len(sessions))
	for j, w := range sessions {
		keys[j], _ = w.cacheIdentity(lang, fp)
	}
	rows, err := s.pool.Query(ctx, `select block,inputs_hash,text from ai_briefing_blocks where lang=$1 and block=any($2) and text<>''`, lang, keys)
	if err != nil {
		return feed, nil
	}
	defer rows.Close()
	cache := map[string]string{}
	for rows.Next() {
		var block, hash, payload string
		if rows.Scan(&block, &hash, &payload) != nil {
			return feed, nil
		}
		cache[block+hash] = payload
	}
	for j, w := range sessions {
		key, hash := w.cacheIdentity(lang, fp)
		payload := cache[key+hash]
		if payload == "" {
			continue
		}
		var response health.AIInsightSlotResponse
		if json.Unmarshal([]byte(payload), &response) != nil {
			continue
		}
		if a, e := health.ValidateAIInsightSlot(w.analysisInput(lang), response); e == nil && a != nil {
			feed.Sessions[j].Analysis = a.Text
		}
	}
	return feed, nil
}

// The lifecycle handles one recent session per pass. A claim is durable
// across retries and a late result cannot replace a newer set of inputs.
func (s *DB) RefreshWorkoutAnalysis(ctx context.Context, cfg AIConfig, lang string) error {
	if !TodayAIInsightGenerationEnabled(s, cfg) {
		return nil
	}
	now := s.dailyInsightNow()
	date := now.In(s.reportTZLocationContext(ctx)).Format(time.DateOnly)
	sessions, err := s.sessions(ctx, date, lang, now, 3, 10)
	if err != nil || len(sessions) == 0 {
		return err
	}
	provider, active, err := ResolveTodayInsightsB1ProviderConfig(cfg)
	if err != nil {
		return err
	}
	fp := AIInsightGenerationFingerprint(cfg, lang)
	for _, w := range sessions {
		key, hash := w.cacheIdentity(lang, fp)
		var lease time.Time
		err = s.pool.QueryRow(ctx, `insert into ai_briefing_blocks(date,lang,block,inputs_hash,text,created_at)
    values($1,$2,$3,$4,'',now())
    on conflict(date,lang,block) do update set inputs_hash=excluded.inputs_hash,text='',created_at=now()
    where ai_briefing_blocks.inputs_hash<>excluded.inputs_hash or
     (ai_briefing_blocks.text='' and ai_briefing_blocks.created_at<now()-interval '30 minutes')
    returning created_at`, w.card.Date, lang, key, hash).Scan(&lease)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		input := w.analysisInput(lang)
		result, err := ai.GenerateAIInsightSlot(ctx, provider, active, input)
		if err != nil {
			return errors.New("workout analysis unavailable")
		}
		candidate := health.AIInsightSlotResponse{Version: health.AIInsightVersion, Slot: "overall", Locale: lang}
		if a := result.Insight; a != nil && result.Review != nil && strings.TrimSpace(a.Text) != "" {
			candidate.Insight = &health.AIInsightSection{Text: a.Text, FactIDs: a.FactIDs}
		}
		payload, err := json.Marshal(candidate)
		if err != nil {
			return err
		}
		if !TodayAIInsightGenerationEnabled(s, cfg) {
			return nil
		}
		_, err = s.pool.Exec(ctx, `update ai_briefing_blocks set text=$6 where date=$1 and lang=$2 and block=$3 and inputs_hash=$4 and created_at=$5 and text=''`, w.card.Date, lang, key, hash, lease, string(payload))
		return err
	}
	return nil
}
