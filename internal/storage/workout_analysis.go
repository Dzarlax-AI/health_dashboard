package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/ai"
	"health-receiver/internal/dayfacts"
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
	fact.Statement += w.comparison
	return health.AIInsightInput{Version: health.AIInsightInputVersion, Date: w.card.Date, Locale: lang, Slot: "overall", Facts: []health.DailyInsightNarrativeFact{fact}}
}

// workoutNote is a stored note. Pulse is what it tells of the pulse; Values are the
// numbers it was allowed to hold, those of the earlier sessions among them.
type workoutNote struct {
	health.AIInsightSlotResponse
	Pulse  string   `json:"pulse,omitempty"`
	Values []string `json:"values,omitempty"`
}

func (n workoutNote) validate(in health.AIInsightInput) (*health.DailyInsightAIInsight, error) {
	in.Facts = slices.Clone(in.Facts)
	in.Facts[0].DisplayValues = append(slices.Clone(in.Facts[0].DisplayValues), n.Values...)
	return health.ValidateAIInsightSlot(in, n.AIInsightSlotResponse)
}

func (w session) cacheIdentity(lang, fp string) (string, string) {
	return "WORKOUT:" + w.card.ID, fmt.Sprintf("%x", sha256.Sum256([]byte(fp+":"+ai.WorkoutNoteRevision+":"+health.AIInsightInputHash(w.analysisInput(lang)))))
}

// The worker also serves recent Activity readers whose UI language differs
// from the report language. Reads only record demand, never start a provider.
func (s *DB) WorkoutAnalysisLocales(primary string, now time.Time) []string {
	locales := []string{primary}
	for _, lang := range []string{"en", "ru", "sr"} {
		if last, ok := s.workoutReaders.Load(lang); ok && lang != primary && last.(time.Time).After(now.Add(-24*time.Hour)) {
			locales = append(locales, lang)
		}
	}
	return locales
}

func (s *DB) ActivityWorkouts(ctx context.Context, lang string, days int, now time.Time, cfg AIConfig) (*health.WorkoutFeed, error) {
	cfg = cfg.ForInsight("workout", lang)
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
	if err := s.addWorkoutSources(ctx, feed.Sessions, i); err != nil {
		log.Printf("workout sources: %v", err)
	}
	if len(sessions) == 0 || !TodayAIInsightGenerationEnabled(s, cfg) {
		return feed, nil
	}
	switch lang {
	case "en", "ru", "sr":
		s.workoutReaders.Store(lang, now)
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
		if payload == "" && cfg.labActive() && !w.recent {
			legacy := cfg
			legacy.lab = nil
			legacy.labSlot = ""
			_, old := w.cacheIdentity(lang, AIInsightGenerationFingerprint(legacy, lang))
			payload = cache[key+old]
		}
		if payload == "" {
			continue
		}
		var response workoutNote
		if json.Unmarshal([]byte(payload), &response) != nil {
			continue
		}
		if a, e := response.validate(w.analysisInput(lang)); e == nil && a != nil {
			feed.Sessions[j].Analysis = a.Text
		}
	}
	return feed, nil
}

// The lifecycle handles one recent session per pass. A claim is durable
// across retries and a late result cannot replace a newer set of inputs.
func (s *DB) RefreshWorkoutAnalysis(ctx context.Context, cfg AIConfig, lang string) error {
	cfg = cfg.ForInsight("workout", lang)
	if cfg.labActive() && (!cfg.lab.rule("workout").Enabled || !s.labCurrent(ctx, cfg)) {
		return nil
	}
	if !TodayAIInsightGenerationEnabled(s, cfg) {
		return nil
	}
	now := s.dailyInsightNow()
	date := now.In(s.reportTZLocationContext(ctx)).Format(time.DateOnly)
	sessions, err := s.sessions(ctx, date, lang, now, 90, 100)
	if err != nil || len(sessions) == 0 {
		return err
	}
	provider, active, err := ResolveInsightProviders(cfg)
	if err != nil {
		return err
	}
	fp := AIInsightGenerationFingerprint(cfg, lang)
	// Include newly ingested historical workouts and existing analyses whose
	// comparison changed. Avoid backfilling the entire history on first use.
	rows, err := s.pool.Query(ctx, `select block,inputs_hash,text<>'' or created_at>now()-interval '30 minutes',case when text<>'' then created_at end,
        case when text like '{%' then coalesce(text::jsonb->>'pulse','') else '' end
        from ai_briefing_blocks where lang=$1 and block like 'WORKOUT:%' and date >= $2`, lang, now.AddDate(0, 0, -91).Format(time.DateOnly))
	if err != nil {
		return err
	}
	cached, told := map[string]string{}, map[string]string{}
	var lastAccepted time.Time
	for rows.Next() {
		var key, hash, pulse string
		var skip bool
		var accepted *time.Time
		if err := rows.Scan(&key, &hash, &skip, &accepted, &pulse); err != nil {
			rows.Close()
			return err
		}
		if accepted != nil && accepted.After(lastAccepted) {
			lastAccepted = *accepted
		}
		if !skip {
			hash = ""
		}
		cached[key], told[key] = hash, pulse
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range sessions {
		key, hash := w.cacheIdentity(lang, fp)
		old, exists := cached[key]
		pulse := told[key]
		if w.recent && w.pulse != nil && w.name != "" && w.name != "Walking" {
			// The readings of the pulse may reach the server after the workout.
			shape, ended, err := s.workoutPulseShape(ctx, w.card.ID)
			if err != nil {
				return err
			}
			if shape == nil && now.Sub(ended) < workoutPulseWait {
				continue
			}
			pulse = dayfacts.PulseKey(w.name, shape)
		}
		if old == hash && pulse == told[key] || !exists && !w.recent {
			continue
		}
		if cfg.labActive() {
			if !w.recent {
				continue
			}
			d := cfg.lab.workoutDecision(now, lastAccepted, hash)
			s.labDecision(ctx, w.card.Date, lang, d)
			if d.Reason != "generate" {
				return nil
			}
		}
		var lease time.Time
		err = s.pool.QueryRow(ctx, `insert into ai_briefing_blocks(date,lang,block,inputs_hash,text,created_at)
    values($1,$2,$3,$4,'',now())
    on conflict(date,lang,block) do update set inputs_hash=excluded.inputs_hash,text='',created_at=now()
    where ai_briefing_blocks.inputs_hash<>excluded.inputs_hash or
     (ai_briefing_blocks.text like '{%' and coalesce(ai_briefing_blocks.text::jsonb->>'pulse','')<>$5) or
     (ai_briefing_blocks.text='' and ai_briefing_blocks.created_at<now()-interval '30 minutes')
    returning created_at`, w.card.Date, lang, key, hash, pulse).Scan(&lease)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		attemptCtx, journal := s.journalContext(ctx, w.card.Date, lang, "workout", w.card.ID)
		text, values, err := s.writeWorkoutNote(attemptCtx, provider, active, w, sessions, lang)
		if err != nil {
			return errors.New("workout analysis unavailable")
		}
		candidate := workoutNote{AIInsightSlotResponse: health.AIInsightSlotResponse{Version: health.AIInsightVersion, Slot: "overall", Locale: lang}, Pulse: pulse, Values: values}
		if text != "" {
			candidate.Insight = &health.AIInsightSection{Text: text, FactIDs: []string{"recent_workout"}}
			if _, err := candidate.validate(w.analysisInput(lang)); err != nil {
				log.Printf("workout note dropped: %v", err)
				candidate.Insight = nil
			}
		}
		payload, err := json.Marshal(candidate)
		if err != nil {
			journal.publication(false, err)
			return err
		}
		if !TodayAIInsightGenerationEnabled(s, cfg) {
			journal.publication(false, nil)
			return nil
		}
		tag, err := s.pool.Exec(ctx, `update ai_briefing_blocks set text=$6 where date=$1 and lang=$2 and block=$3 and inputs_hash=$4 and created_at=$5 and text=''`, w.card.Date, lang, key, hash, lease, string(payload))
		journal.publication(tag.RowsAffected() == 1, err)
		return err
	}
	return nil
}
