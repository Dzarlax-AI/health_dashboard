package storage

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"health-receiver/internal/health"
)

// RefreshCurrentAIInsights is the shared post-derived/restart/tick entry point.
// Provider work is asynchronous and uses the existing exact-material leases.
func (s *DB) RefreshCurrentAIInsights(ctx context.Context, cfg AIConfig, lang, trigger string) error {
	if !TodayAIInsightGenerationEnabled(s, cfg.ForInsight("default", lang)) {
		return nil
	}
	snapshot, err := s.BuildTodayInsightSnapshot(ctx, lang, s.dailyInsightNow())
	if err != nil {
		return err
	}
	if snapshot != nil && cfg.useLetter(lang) {
		s.QueuePatterns(snapshot.PatternSeed)
	}
	return s.ScheduleSnapshotAIInsights(ctx, snapshot, cfg, lang, trigger)
}

func (s *DB) ScheduleSnapshotAIInsights(ctx context.Context, snapshot *health.DailyInsightSnapshot, cfg AIConfig, lang, trigger string) error {
	if snapshot == nil || snapshot.Date != s.dailyInsightNow().In(s.reportTZLocation()).Format("2006-01-02") {
		return nil
	}
	// Only a refresh of the derived data can bring the facts a text waits for. The
	// other triggers follow the clock or the texts themselves.
	if err := s.releaseHeldSlots(ctx, snapshot.Date, lang, trigger == "derived_refresh"); err != nil {
		return err
	}
	concluded, err := s.refreshConclusionWording(ctx, cfg, lang, trigger)
	if err != nil {
		log.Printf("day conclusion: wording: %v", err)
	}
	entries, err := s.GetDailyInsightNarrativeSlots(snapshot.Date, lang)
	if err != nil {
		return err
	}
	siblings := []health.AIInsightSibling{}
	terminal := true
	for _, slot := range []string{"sleep", "recovery", "energy"} {
		input, eligible := health.BuildAIInsightInput(snapshot, lang, slot, nil)
		if input.Locale == "" {
			input.Locale = lang
		}
		sibling, err := s.refreshAIInsightSlot(ctx, snapshot, cfg, input, slot, eligible, trigger, entries)
		if err != nil {
			return err
		}
		siblings = append(siblings, sibling)
		if sibling.State == DailyInsightStateCold || sibling.State == DailyInsightStateGenerating {
			terminal = false
		}
	}
	if concluded {
		return nil
	}
	input, eligible := health.BuildAIInsightInput(snapshot, lang, "overall", siblings)
	if input.Locale == "" {
		input.Locale = lang
	}
	if !terminal && len(input.Siblings) > 0 {
		s.observeAIGenerationStatus(ctx, AIGenerationStatus{Pipeline: "today", Date: snapshot.Date, Lang: lang, Slot: "overall", State: DailyInsightStateCold, ReasonCode: "waiting_for_domains", Trigger: trigger})
		return nil
	}
	_, err = s.refreshAIInsightSlot(ctx, snapshot, cfg, input, "overall", eligible, trigger, entries)
	return err
}

func (s *DB) refreshAIInsightSlot(ctx context.Context, snapshot *health.DailyInsightSnapshot, cfg AIConfig, input health.AIInsightInput, slot string, eligible bool, trigger string, entries map[string]DailyInsightNarrativeSlot) (health.AIInsightSibling, error) {
	cfg = cfg.ForInsight(slot, input.Locale)
	input = s.InsightMaterial(cfg, snapshot, input)
	lang := input.Locale
	if lang == "" {
		lang = "en"
	}
	sibling := health.AIInsightSibling{Slot: slot, State: DailyInsightStateDisabled}
	status := AIGenerationStatus{Pipeline: "today", Date: snapshot.Date, Lang: lang, Slot: slot, State: DailyInsightStateDisabled, ReasonCode: "no_eligible_facts", Trigger: trigger}
	if !TodayAIInsightGenerationEnabled(s, cfg) {
		status.ReasonCode = "disabled"
		s.observeAIGenerationStatus(ctx, status)
		return sibling, nil
	}
	if cfg.labActive() && !eligible {
		s.labDecision(ctx, snapshot.Date, lang, LabDecision{At: s.dailyInsightNow(), Slot: slot, Trigger: trigger, Reason: "no_eligible_facts"})
	}
	if !eligible {
		s.observeAIGenerationStatus(ctx, status)
		return sibling, nil
	}
	hash := health.AIInsightInputHash(input)
	fingerprint := AIInsightGenerationFingerprint(cfg, lang)
	status.MaterialHash, status.ProviderFingerprint = hash, fingerprint
	entry, found := entries[slot]
	waits := slot != health.DailyInsightNarrativeOverallSlot && s.waitsForFacts(snapshot.Date, lang, slot)
	if found && entry.MaterialInputHash == hash && entry.ProviderFingerprint == fingerprint {
		sibling.State = entry.GenerationState
		status.State = entry.GenerationState
		status.RetryAfter = entry.RetryAfter
		if entry.GenerationState == DailyInsightStateReady && entry.NarrativeInputHash == hash {
			var candidate health.AIInsightSlotResponse
			if err := json.Unmarshal(entry.Narrative, &candidate); err == nil {
				if insight, err := health.ValidateAIInsightSlot(input, candidate); err == nil {
					if insight == nil {
						sibling.State = DailyInsightStateDisabled
						status.State = DailyInsightStateDisabled
						status.ReasonCode = "no_added_value"
					} else {
						sibling.Text = insight.Text
						sibling.AlternativeAction = insight.AlternativeAction
						status.ReasonCode = "ready"
					}
					s.observeAIGenerationStatus(ctx, status)
					return sibling, nil
				}
			}
			if err := s.InvalidateDailyInsightNarrativeSlot(ctx, snapshot.Date, lang, slot, hash, fingerprint); err != nil {
				return sibling, err
			}
		}
		if !waits && entry.RetryAfter != nil && entry.RetryAfter.After(s.dailyInsightNow()) {
			status.ReasonCode = "backoff"
			s.observeAIGenerationStatus(ctx, status)
			return sibling, nil
		}
		if entry.LeaseUntil != nil && entry.LeaseUntil.After(s.dailyInsightNow()) {
			status.ReasonCode = "lease_busy"
			s.observeAIGenerationStatus(ctx, status)
			return sibling, nil
		}
	}
	if waits {
		sibling.State = DailyInsightStateFailed
		status.State, status.ReasonCode = DailyInsightStateFailed, "facts_pending"
		s.observeAIGenerationStatus(ctx, status)
		return sibling, nil
	}
	if cfg.labActive() {
		d := cfg.InsightDecision(input, entry, s.dailyInsightNow())
		d.Trigger = trigger
		s.labDecision(ctx, snapshot.Date, lang, d)
		if d.Reason != "generate" {
			sibling.State = DailyInsightStateDisabled
			status.State = DailyInsightStateDisabled
			status.ReasonCode = d.Reason
			s.observeAIGenerationStatus(ctx, status)
			return sibling, nil
		}
		cfg.labEvent = d.Event
		cfg.labDays = cfg.lab.rule(d.Event).Days
	}
	sibling.State = DailyInsightStateCold
	status.State = DailyInsightStateCold
	status.ReasonCode = "queued"
	s.ScheduleAIInsightSlotAsync(snapshot, cfg, input)
	s.observeAIGenerationStatus(ctx, status)
	return sibling, nil
}

func (s *DB) recordAIInsightAttempt(ctx context.Context, snapshot *health.DailyInsightSnapshot, input health.AIInsightInput, fingerprint, reason string, success bool) {
	now := s.dailyInsightNow()
	var current bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM daily_insight_narrative_slots WHERE date=$1 AND lang=$2 AND slot=$3 AND material_input_hash=$4 AND provider_fingerprint=$5)`, snapshot.Date, input.Locale, input.Slot, health.AIInsightInputHash(input), fingerprint).Scan(&current); err != nil || !current {
		return
	}
	status := AIGenerationStatus{Pipeline: "today", Date: snapshot.Date, Lang: input.Locale, Slot: input.Slot, MaterialHash: health.AIInsightInputHash(input), ProviderFingerprint: fingerprint, State: DailyInsightStateGenerating, ReasonCode: reason, LastAttemptAt: &now}
	if success {
		status.State = DailyInsightStateReady
		status.LastSuccessAt = &now
	} else if reason != "provider_started" {
		status.State = DailyInsightStateFailed
		retry := now.Add(5 * time.Minute)
		status.RetryAfter = &retry
	}
	_ = s.saveAIGenerationStatus(ctx, status)
}

// Coalesce completed uploads and domain results per tenant without blocking ingest. The periodic
// lifecycle tick also covers process restarts and missed signals.
func (s *DB) InsightUpdates() <-chan struct{} {
	s.insightWakeOnce.Do(func() { s.insightWake = make(chan struct{}, 1) })
	return s.insightWake
}

func (s *DB) NotifyInsightUpdate() {
	s.InsightUpdates()
	select {
	case s.insightWake <- struct{}{}:
	default:
	}
}
