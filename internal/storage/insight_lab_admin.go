package storage

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

type InsightLabRequest struct {
	Action   string            `json:"action"`
	Config   *InsightLabConfig `json:"config,omitempty"`
	Provider string            `json:"provider,omitempty"`
	Key      string            `json:"key,omitempty"`
	Date     string            `json:"date,omitempty"`
	Slot     string            `json:"slot,omitempty"`
	Pairs    []LabPair         `json:"pairs,omitempty"`
}
type LabResult struct {
	Pair     LabPair             `json:"pair"`
	Status   string              `json:"status"`
	Attempts []ai.JournalAttempt `json:"attempts"`
}
type InsightLabResponse struct {
	Simulation *LabSimulation   `json:"simulation,omitempty"`
	Config     InsightLabConfig `json:"config"`
	Configured []string         `json:"configured"`
	Today      string           `json:"today"`
	Decisions  []LabDecision    `json:"decisions"`
	Results    []LabResult      `json:"results"`
	Preview    *LabDecision     `json:"preview,omitempty"`
	Facts      []string         `json:"facts"`
}

var labBusy sync.Map
var ErrLabInvalid = errors.New("invalid insight lab request")
var ErrLabMissing = errors.New("unavailable insight input")
var ErrLabBusy = errors.New("comparison in progress")

func (s *DB) LabAllowed(ctx context.Context, schema string) bool {
	return s.journalAllowed(ctx, schema)
}
func (s *DB) InsightLab(ctx context.Context, schema string, defaults AIConfig, q InsightLabRequest) (InsightLabResponse, error) {
	out := InsightLabResponse{Configured: []string{}, Decisions: []LabDecision{}, Results: []LabResult{}, Facts: []string{}}
	if !s.journalAllowed(ctx, schema) {
		return out, ErrJournalForbidden
	}
	cfg := s.GetAIConfig(defaults)
	c, keys, err := s.labSettings(ctx, cfg)
	if err != nil {
		return out, err
	}
	out.Today = s.Today()
	switch q.Action {
	case "read":
	case "key":
		key := strings.TrimSpace(q.Key)
		if !slices.Contains(labProviders, q.Provider) || len(key) < 8 || len(key) > 4096 || strings.ContainsAny(key, " \t\n\r") {
			return out, ErrLabInvalid
		}
		if err = s.SaveSettings(map[string]string{labKey(q.Provider): key}); err != nil {
			return out, err
		}
		keys[q.Provider] = key
	case "apply", "preview", "compare":
		if q.Config == nil || !q.Config.valid() {
			return out, ErrLabInvalid
		}
		c = *q.Config
		ready := func(p LabPair) bool {
			return p.Author.valid() && p.Reviewer.valid() && keys[p.Author.Provider] != "" && keys[p.Reviewer.Provider] != ""
		}
		if q.Action == "apply" {
			if c.Enabled {
				if !TodayInsightsB1PreviewEnabled(s) {
					return out, ErrLabMissing
				}
				for _, r := range c.Routes {
					if !ready(c.pair(r.Slot)) {
						return out, ErrLabMissing
					}
				}
			}
			raw, err := json.Marshal(c)
			if err != nil {
				return out, err
			}
			if err = s.SaveSettings(map[string]string{labSetting: string(raw)}); err != nil {
				return out, err
			}
			s.NotifyInsightUpdate()
		} else {
			if !slices.Contains(labSlots[1:], q.Slot) || q.Date > out.Today || q.Date < subtractDays(out.Today, 89) {
				return out, ErrLabInvalid
			}
			if q.Action == "compare" {
				if !TodayInsightsB1PreviewEnabled(s) || len(q.Pairs) < 1 || len(q.Pairs) > 3 {
					return out, ErrLabInvalid
				}
				for _, p := range q.Pairs {
					if !ready(p) {
						return out, ErrLabMissing
					}
				}
				if _, busy := labBusy.LoadOrStore(s, true); busy {
					return out, ErrLabBusy
				}
				defer labBusy.Delete(s)
			}
			in, letter, err := s.labInput(ctx, q.Date, q.Slot, c, cfg)
			if err != nil {
				return out, err
			}
			entries, err := s.GetDailyInsightNarrativeSlots(q.Date, "ru")
			if err != nil {
				return out, err
			}
			state := labState(in, s.dailyInsightNow())
			d := c.decide(q.Slot, baselineOf(entries[q.Slot]), state)
			d.Trigger = "preview"
			out.Preview = &d
			if q.Action == "preview" {
				sim, e := s.simulateEnergy(ctx, c, q.Date)
				if e != nil {
					return out, e
				}
				out.Simulation = &sim
			}
			if q.Action == "compare" {
				event := d.Event
				if event == "" {
					event = c.applicableEvent(q.Slot, baselineOf(entries[q.Slot]), state)
				}
				in = limitLabHistory(in, c.rule(event).Days)
				cfg.labKeys = keys
				out.Results = make([]LabResult, len(q.Pairs))
				var wg sync.WaitGroup
				for i, p := range q.Pairs {
					wg.Add(1)
					go func() {
						defer wg.Done()
						out.Results[i] = labCompare(ctx, cfg, p, in, letter)
					}()
				}
				wg.Wait()
			}
			for _, f := range in.Facts {
				out.Facts = append(out.Facts, f.ID)
			}

		}
	default:
		return out, ErrLabInvalid
	}
	out.Config = c
	for _, id := range labProviders {
		if keys[id] != "" {
			out.Configured = append(out.Configured, id)
		}
	}
	if q.Action != "read" {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT payload FROM ai_insight_attempts WHERE outcome='decision' AND started_at>now()-interval '2160 hours' ORDER BY started_at DESC LIMIT 100`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var d LabDecision
		var data []byte
		if err = rows.Scan(&data); err != nil {
			return out, err
		}
		if json.Unmarshal(data, &d) == nil {
			out.Decisions = append(out.Decisions, d)
		}
	}
	return out, rows.Err()
}

// A replay reconstructs a single local day and never takes a publication lease.
func (s *DB) labInput(ctx context.Context, date, slot string, c InsightLabConfig, cfg AIConfig) (health.AIInsightInput, bool, error) {
	var zero health.AIInsightInput
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil {
		return zero, false, err
	}
	day, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil {
		return zero, false, ErrLabInvalid
	}
	now := s.dailyInsightNow().In(loc)
	today := date == now.Format(time.DateOnly)
	if !today {
		now = day.AddDate(0, 0, 1).Add(-time.Second)
	}
	if slot == "workout" {
		sessions, err := s.sessions(ctx, date, "ru", now, 1, 100)
		if err != nil {
			return zero, false, err
		}
		for _, w := range sessions {
			if w.card.Date == date {
				return w.analysisInput("ru"), w.comparison != "", nil
			}
		}
		return zero, false, ErrLabMissing
	}
	var snap *health.DailyInsightSnapshot
	if today {
		snap, err = s.BuildTodayInsightSnapshot(ctx, "ru", now)
	} else {
		snap, err = s.historicalSnapshot(ctx, date, "ru", func(x *health.DailyInsightSnapshot, b *health.BriefingResponse) {
			if x.Date != date || b.Date != date {
				return
			}
			x.DayPart = "evening"
			x.EveningActivity = health.EveningActivityFact(b, "ru")
			s.addPersonalWindow(ctx, x, b, "ru", now, 121)
		})
	}
	if err != nil && !errors.Is(err, errNoHistoricalMetrics) {
		return zero, false, err
	}
	if err != nil || snap == nil || snap.Date != date {
		return zero, false, ErrLabMissing
	}
	var siblings []health.AIInsightSibling
	if slot == "overall" {
		entries, e := s.GetDailyInsightNarrativeSlots(date, "ru")
		if e != nil {
			return zero, false, e
		}
		for _, key := range []string{"sleep", "recovery", "energy"} {
			input, ok := health.BuildAIInsightInput(snap, "ru", key, nil)
			entry := entries[key]
			if !ok || entry.UpdatedAt.After(now) || entry.ProviderFingerprint != AIInsightGenerationFingerprint(cfg.ForInsight(key, "ru"), "ru") || entry.MaterialInputHash != entry.NarrativeInputHash || entry.GenerationState != DailyInsightStateReady || entry.NarrativeInputHash != health.AIInsightInputHash(input) {
				continue
			}
			var candidate health.AIInsightSlotResponse
			if json.Unmarshal(entry.Narrative, &candidate) != nil {
				continue
			}
			if v, e := health.ValidateAIInsightSlot(input, candidate); e == nil && v != nil {
				siblings = append(siblings, health.AIInsightSibling{Slot: key, State: "ready", Text: v.Text, AlternativeAction: v.AlternativeAction})
			}
		}
	}
	in, ok := health.BuildAIInsightInput(snap, "ru", slot, siblings)
	if !ok {
		return zero, false, ErrLabMissing
	}
	if today {
		s.AddRecentInsightTopics(ctx, &in)
	}
	if today && c.rule("pattern").Enabled && c.rule("pattern").Overall {
		in = s.WithPatterns(snap, in)
	}
	_ = s.PrepareInsightStory(ctx, &in)
	return in, slot == "overall", nil
}
func labCompare(ctx context.Context, cfg AIConfig, pair LabPair, in health.AIInsightInput, letter bool) LabResult {
	out := LabResult{Pair: pair, Status: "failed", Attempts: []ai.JournalAttempt{}}
	cfg.lab = &InsightLabConfig{Routes: []LabRoute{{Slot: "default", Pair: pair}}}
	cfg.labSlot = in.Slot
	p, c, err := ResolveInsightProviders(cfg)
	if err != nil {
		return out
	}
	ctx = ai.WithInsightJournal(ai.WithSingleAttempt(ctx), func(a ai.JournalAttempt) { a.Facts = nil; out.Attempts = append(out.Attempts, a) })
	generate := ai.GenerateTodayInsight
	if letter {
		generate = ai.GenerateReviewedLetter
	}
	result, err := generate(ctx, p, c, in, nil)
	if err == nil && result.Insight == nil {
		out.Status = "no_added_value"
	} else if err == nil && result.Review != nil {
		out.Status = "ready"
	} else if len(out.Attempts) > 0 {
		out.Status = out.Attempts[len(out.Attempts)-1].Reason
	}
	return out
}
