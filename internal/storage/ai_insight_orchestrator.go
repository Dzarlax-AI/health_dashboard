package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

// Independent opinions retain their own preview authorization. Approval of the
// retired explanatory narrative must not authorize this generation pipeline.
func TodayAIInsightGenerationEnabled(s *DB, cfg AIConfig) bool {
	if cfg.labActive() {
		_, _, e1 := cfg.labResolve(false)
		_, _, e2 := cfg.labResolve(true)
		return e1 == nil && e2 == nil && TodayInsightsB1PreviewEnabled(s)
	}
	return cfg.Enabled() && (cfg.ReviewProvider == "" || cfg.SettingsFor(cfg.ReviewProvider).APIKey != "") && TodayInsightsB1PreviewEnabled(s)
}

// The tenant switch never opts a profile into AI or changes providers.
func (cfg AIConfig) useLetter(lang string) bool {
	return (cfg.lab != nil && lang == "ru") || cfg.LetterEnabled && lang == "ru" && cfg.ReviewProvider == ""
}

// readerGender is the gender a text of this language shows. English shows none, so a
// choice there changes no text and asks for none anew.
func readerGender(cfg AIConfig, lang string) string {
	if lang == "ru" || lang == "sr" {
		return cfg.ReaderGender
	}
	return ""
}

// genderKey is empty without a choice, so the stored texts keep their keys.
func genderKey(cfg AIConfig, lang string) string {
	if g := readerGender(cfg, lang); g != "" {
		return "|reader=" + g
	}
	return ""
}

// AIInsightGenerationFingerprint has a new contract identity. Historical B1
// approvals and cached explanatory prose can never authorize/render this mode.
func AIInsightGenerationFingerprint(cfg AIConfig, lang string) string {
	if cfg.labActive() {
		var history []int
		for _, rule := range cfg.lab.Rules {
			if cfg.labSlot == "overall" || cfg.labSlot == rule.Event {
				history = append(history, rule.Days)
			}
		}
		return labDigest([]any{"insight-lab-v1", history, cfg.labSlot, cfg.lab.pair(cfg.labSlot), lang + genderKey(cfg, lang), cfg.MaxOutputTokens, ai.AIInsightPromptRevision, ai.NotePromptRevision, ai.AIInsightReviewFingerprint()})
	}
	if !cfg.Enabled() {
		return "disabled|ai-second-opinion|" + lang
	}
	_, resolved, err := resolveInsightAuthor(cfg)
	if err != nil {
		return "invalid|ai-second-opinion|" + lang
	}
	review := "same"
	if cfg.useLetter(lang) {
		review += "|letter-v1"
	}
	if cfg.ReviewProvider != "" {
		_, rc, err := resolveReview(cfg)
		if err != nil {
			return "invalid-review|" + lang
		}
		review = ai.HashForGeneration("", ai.GenerationFingerprint{Provider: cfg.ReviewProvider, Model: rc.Model, ReasoningEffort: rc.ReasoningEffort, MaxOutputTokens: ai.TodayReviewMaxTokens})
	}
	return ai.HashForGeneration(review, ai.GenerationFingerprint{
		Provider: cfg.Provider, Model: resolved.Model, ReasoningEffort: resolved.ReasoningEffort,
		MaxOutputTokens: resolved.MaxOutputTokens,
		PromptRevision:  ai.AIInsightPromptRevision + "|" + ai.NotePromptRevision + "|" + ai.AIInsightReviewFingerprint() + "|" + lang + genderKey(cfg, lang),
	})
}

// ScheduleAIInsightSlotAsync retains the existing durable lease/CAS/backoff
// and latest-wins debounce, now keyed independently for every eligible slot.
func (s *DB) ScheduleAIInsightSlotAsync(snapshot *health.DailyInsightSnapshot, cfg AIConfig, input health.AIInsightInput) bool {
	if snapshot == nil || !TodayAIInsightGenerationEnabled(s, cfg) || input.Version != health.AIInsightInputVersion ||
		snapshot.Date != s.dailyInsightNow().In(s.reportTZLocation()).Format("2006-01-02") {
		return false
	}
	materialHash := health.AIInsightInputHash(input)
	providerFingerprint := AIInsightGenerationFingerprint(cfg, input.Locale)
	if materialHash == "" || providerFingerprint == "" {
		return false
	}
	ctx, cancel := queryCtx()
	defer cancel()
	if err := s.UpsertDailyInsightNarrativeSlot(ctx, DailyInsightNarrativeSlot{
		Date: snapshot.Date, Lang: input.Locale, Slot: input.Slot,
		MaterialInputHash: materialHash, ProviderFingerprint: providerFingerprint,
	}); err != nil {
		log.Printf("AI insight slot: initialize date=%s lang=%s slot=%s: %v", snapshot.Date, input.Locale, input.Slot, err)
		return false
	}
	entries, err := s.GetDailyInsightNarrativeSlots(snapshot.Date, input.Locale)
	if err != nil {
		log.Printf("AI insight slot: read date=%s lang=%s slot=%s: %v", snapshot.Date, input.Locale, input.Slot, err)
		return false
	}
	if entry, found := entries[input.Slot]; found && entry.MaterialInputHash == materialHash &&
		entry.ProviderFingerprint == providerFingerprint && entry.NarrativeInputHash == materialHash &&
		entry.GenerationState == DailyInsightStateReady && len(entry.Narrative) > 0 {
		return false
	}
	key := snapshot.Date + "|" + input.Locale + "|" + input.Slot
	// Ingest already coalesces sync chunks. Start the latest material now.
	inputCopy := input
	work := dailyInsightNarrativeSlotWork{snapshot: snapshot, aiCfg: cfg, lang: input.Locale,
		aiInsightInput: &inputCopy, materialHash: materialHash, providerFingerprint: providerFingerprint,
		notBefore: s.dailyInsightNow()}
	for {
		created := newDailyInsightNarrativeCoordinator()
		actual, loaded := s.dailyInsightInFlight.LoadOrStore(key, created)
		coordinator, ok := actual.(*dailyInsightNarrativeCoordinator)
		if !ok {
			return false
		}
		scheduled, open := coordinator.schedule(work)
		if !open {
			continue
		}
		if !loaded {
			go s.runDailyInsightNarrativeCoordinator(key, coordinator)
		}
		return scheduled || !loaded
	}
}

func (s *DB) EnsureAIInsightSlot(ctx context.Context, snapshot *health.DailyInsightSnapshot, cfg AIConfig, input health.AIInsightInput, materialHash, providerFingerprint string) error {
	if snapshot == nil || input.Version != health.AIInsightInputVersion || input.Locale == "" || input.Slot == "" ||
		materialHash == "" || providerFingerprint == "" || health.AIInsightInputHash(input) != materialHash {
		return fmt.Errorf("invalid AI insight generation input")
	}
	if !TodayAIInsightGenerationEnabled(s, cfg) {
		return nil
	}
	if snapshot.Date != s.dailyInsightNow().In(s.reportTZLocation()).Format("2006-01-02") {
		return fmt.Errorf("refusing historical AI insight generation")
	}
	if cfg.labActive() {
		if !s.labCurrent(ctx, cfg) {
			return nil
		}
	}
	provider, active, err := ResolveInsightProviders(cfg)
	if err != nil {
		return err
	}
	lease, err := s.ClaimDailyInsightNarrativeSlotGeneration(ctx, snapshot.Date, input.Locale, input.Slot, materialHash, providerFingerprint, s.dailyInsightNow())
	if err != nil || lease == "" {
		return err
	}
	// Wake the dependent overview only after a real domain attempt. Rebuild
	// from current facts so a late completion cannot restore an old packet.
	if input.Slot != health.DailyInsightNarrativeOverallSlot && snapshot.RecentWorkout == nil {
		defer s.NotifyInsightUpdate()
	}
	generationCtx, cancel := context.WithTimeout(ctx, dailyInsightGenerationDeadline)
	defer cancel()
	s.recordAIInsightAttempt(ctx, snapshot, input, providerFingerprint, "provider_started", false)
	reason := "provider_error"
	if input.Slot != health.DailyInsightNarrativeOverallSlot {
		return s.saveSectionNote(ctx, generationCtx, cfg, snapshot, input, materialHash, providerFingerprint, lease)
	}
	s.AddRecentInsightTopics(generationCtx, &input)
	writerInput := input
	generate := ai.GenerateTodayInsight
	if cfg.useLetter(input.Locale) {
		if !cfg.labActive() {
			writerInput = s.WithPatterns(snapshot, input)
		}
		_ = s.PrepareInsightStory(generationCtx, &writerInput)
		generate = ai.GenerateReviewedLetter
	}
	var baseline *labBaseline
	if cfg.labActive() {
		baseline = labState(input, s.dailyInsightNow())
		baseline.Event = cfg.labEvent
		writerInput = limitLabHistory(writerInput, cfg.labDays)
	}
	generationCtx, journal := s.journalContext(generationCtx, snapshot.Date, input.Locale, input.Slot, "")
	generated, generationErr := generate(generationCtx, provider, active, writerInput, func(a ai.InsightAttempt) {
		reason = a.Reason
		log.Printf("AI insight slot=%s attempt=%d reason=%s author_ms=%d review_ms=%d", input.Slot, a.Number, a.Reason, a.AuthorMS, a.ReviewMS)
	})
	if generationErr != nil {
		s.recordAIInsightAttempt(ctx, snapshot, input, providerFingerprint, reason, false)
		_, failErr := s.FailDailyInsightNarrativeSlotGeneration(ctx, snapshot.Date, input.Locale, input.Slot, materialHash, providerFingerprint, lease, s.dailyInsightNow())
		if failErr != nil {
			return fmt.Errorf("generate AI insight: %v; record failure: %w", generationErr, failErr)
		}
		return generationErr
	}
	var section *health.AIInsightSection
	if generated.Insight != nil {
		section = &health.AIInsightSection{PartialEvidence: generated.Insight.PartialEvidence, Text: generated.Insight.Text, FactIDs: generated.Insight.FactIDs,
			Stance: generated.Insight.Stance, AlternativeAction: generated.Insight.AlternativeAction}
	}
	stored := struct {
		health.AIInsightSlotResponse
		Lab          *labBaseline      `json:"lab,omitempty"`
		Fingerprints map[string]string `json:"fact_fingerprints,omitempty"`
		StorySport   string            `json:"story_sport,omitempty"`
	}{AIInsightSlotResponse: health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: input.Locale, Slot: input.Slot, Insight: section}}
	stored.Lab = baseline
	if section != nil {
		stored.Fingerprints = cardFingerprints(input)
		stored.StorySport = citedSport(writerInput, section.FactIDs)
	}
	payload, err := json.Marshal(stored)
	if err != nil {
		journal.publication(false, err)
		return err
	}
	saved, err := s.SaveDailyInsightNarrativeSlot(ctx, snapshot.Date, input.Locale, input.Slot, materialHash, providerFingerprint, lease, payload)
	journal.publication(saved, err)
	if err != nil {
		_, failErr := s.FailDailyInsightNarrativeSlotGeneration(ctx, snapshot.Date, input.Locale, input.Slot, materialHash, providerFingerprint, lease, s.dailyInsightNow())
		if failErr != nil {
			return fmt.Errorf("save AI insight: %v; record failure: %w", err, failErr)
		}
		return err
	}
	if !saved {
		return nil // stale material or a lost lease cannot be rendered
	}
	s.recordAIInsightAttempt(ctx, snapshot, input, providerFingerprint, "ready", true)
	return nil
}

// saveSectionNote writes and keeps the note of the sleep, recovery or energy block.
func (s *DB) saveSectionNote(ctx, callCtx context.Context, cfg AIConfig, snapshot *health.DailyInsightSnapshot,
	input health.AIInsightInput, materialHash, fingerprint, lease string) error {
	seen := s.factsSeen()
	callCtx, journal := s.journalContext(callCtx, snapshot.Date, input.Locale, input.Slot, "")
	note, err := s.writeSectionNote(callCtx, cfg, input)
	var payload []byte
	if err == nil {
		payload, err = json.Marshal(note)
	}
	saved := false
	if err == nil {
		saved, err = s.SaveDailyInsightNarrativeSlot(ctx, snapshot.Date, input.Locale, input.Slot, materialHash, fingerprint, lease, payload)
	}
	journal.publication(saved, err)
	if err != nil {
		reason := "provider_error"
		var wait *factsWait
		if errors.As(err, &wait) {
			reason = "facts_pending"
		}
		s.recordAIInsightAttempt(ctx, snapshot, input, fingerprint, reason, false)
		if _, failErr := s.FailDailyInsightNarrativeSlotGeneration(ctx, snapshot.Date, input.Locale, input.Slot, materialHash, fingerprint, lease, s.dailyInsightNow()); failErr != nil {
			return fmt.Errorf("section note: %v; record failure: %w", err, failErr)
		}
		if wait != nil {
			s.holdForFacts(snapshot.Date, input.Locale, input.Slot, wait, seen)
			return nil
		}
		return err
	}
	if saved {
		s.recordAIInsightAttempt(ctx, snapshot, input, fingerprint, "ready", true)
	}
	return nil
}

func resolveReview(cfg AIConfig) (ai.Provider, ai.ProviderConfig, error) {
	cfg = cfg.Clone()
	cfg.Provider = cfg.ReviewProvider
	r := cfg.ActiveSettings()
	if r.APIKey == "" {
		return nil, ai.ProviderConfig{}, fmt.Errorf("review provider unavailable")
	}
	r.Model, r.ReasoningEffort = cfg.ReviewModel, cfg.ReviewReasoning
	cfg.SetSettingsFor(cfg.Provider, r)
	return ResolveTodayInsightsB1ProviderConfig(cfg)
}

func resolveInsightAuthor(cfg AIConfig) (ai.Provider, ai.ProviderConfig, error) {
	p, c, err := ResolveTodayInsightsB1ProviderConfig(cfg)
	if err == nil && cfg.MaxOutputTokens > ai.DailyInsightMaxTokens {
		c.MaxOutputTokens = min(cfg.MaxOutputTokens, ai.TodayWriterMaxTokens)
	}
	return p, c, err
}

// ResolveInsightProviders binds both roles before the first request.
func ResolveInsightProviders(cfg AIConfig) (ai.Provider, ai.ProviderConfig, error) {
	if cfg.labActive() {
		p, c, e := cfg.labResolve(false)
		if e != nil {
			return nil, c, e
		}
		v, r, e := cfg.labResolve(true)
		if e != nil {
			return nil, c, e
		}
		return ai.WithInsightReviewer(p, v, r), c, nil
	}
	p, c, err := resolveInsightAuthor(cfg)
	if err != nil || cfg.ReviewProvider == "" {
		return p, c, err
	}
	reviewer, rc, err := resolveReview(cfg)
	if err != nil {
		return nil, ai.ProviderConfig{}, err
	}
	return ai.WithInsightReviewer(p, reviewer, rc), c, nil
}
