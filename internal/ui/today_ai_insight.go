package ui

import (
	"context"
	"encoding/json"
	"log"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// resolveTodayAIInsights keeps the provider packet separate from the rendered
// snapshot. Domain opinions settle first; overall sees the accepted siblings
// or explicit fallback markers and is re-keyed when a late sibling changes.
func resolveTodayAIInsights(ctx context.Context, db *storage.DB, snapshot *health.DailyInsightSnapshot,
	cfg storage.AIConfig, lang, providerFingerprint string) (result *health.DailyInsightSnapshot, generationStates []clientapi.TodayInsightSlotGeneration, resultErr error) {
	defer func() {
		if resultErr != nil {
			return
		}
		diagnostics, err := db.GetAIGenerationStatuses(ctx, snapshot.Date, lang)
		if err != nil {
			return
		}
		for i := range generationStates {
			for _, d := range diagnostics {
				if d.Pipeline == "today" && d.Slot == generationStates[i].Key {
					generationStates[i].ReasonCode = d.ReasonCode
					generationStates[i].LastAttemptAt = d.LastAttemptAt
					generationStates[i].LastSuccessAt = d.LastSuccessAt
				}
			}
		}
	}()
	if err := db.ScheduleSnapshotAIInsights(ctx, snapshot, cfg, lang, "request"); err != nil {
		log.Printf("today AI insight: background scheduling unavailable: %v", err)
	}
	entries, err := db.GetDailyInsightNarrativeSlots(snapshot.Date, lang)
	if err != nil {
		return nil, nil, err
	}
	rendered := snapshot
	states := make([]clientapi.TodayInsightSlotGeneration, 0, 4)
	siblings := make([]health.AIInsightSibling, 0, 3)
	allDomainsTerminal := true
	for _, slot := range []string{"sleep", "recovery", "energy"} {
		input, eligible := health.BuildAIInsightInput(snapshot, lang, slot, nil)
		if !eligible {
			states = append(states, clientapi.TodayInsightSlotGeneration{Key: slot, State: storage.DailyInsightStateDisabled, FreshForSnapshot: true})
			siblings = append(siblings, health.AIInsightSibling{Slot: slot, State: storage.DailyInsightStateDisabled})
			continue
		}
		var insight *health.DailyInsightAIInsight
		var state clientapi.TodayInsightSlotGeneration
		rendered, insight, state, err = resolveOneTodayAIInsight(ctx, db, rendered, snapshot, cfg, input, providerFingerprint, entries)
		if err != nil {
			return nil, nil, err
		}
		states = append(states, state)
		sibling := health.AIInsightSibling{Slot: slot, State: state.State}
		if insight != nil {
			sibling.Text = insight.Text
			sibling.AlternativeAction = insight.AlternativeAction
		}
		siblings = append(siblings, sibling)
		if state.State == storage.DailyInsightStateCold || state.State == storage.DailyInsightStateGenerating {
			allDomainsTerminal = false
		}
	}
	input, eligible := health.BuildAIInsightInput(snapshot, lang, health.DailyInsightNarrativeOverallSlot, siblings)
	if !eligible {
		states = append(states, clientapi.TodayInsightSlotGeneration{Key: health.DailyInsightNarrativeOverallSlot, State: storage.DailyInsightStateDisabled, FreshForSnapshot: true})
		return rendered, states, nil
	}
	if !allDomainsTerminal {
		states = append(states, clientapi.TodayInsightSlotGeneration{Key: health.DailyInsightNarrativeOverallSlot, State: storage.DailyInsightStateCold, FreshForSnapshot: false})
		return rendered, states, nil
	}
	var state clientapi.TodayInsightSlotGeneration
	rendered, _, state, err = resolveOneTodayAIInsight(ctx, db, rendered, snapshot, cfg, input, providerFingerprint, entries)
	if err != nil {
		return nil, nil, err
	}
	states = append(states, state)

	return rendered, states, nil
}

func resolveOneTodayAIInsight(ctx context.Context, db *storage.DB, rendered, generationSnapshot *health.DailyInsightSnapshot,
	cfg storage.AIConfig, input health.AIInsightInput, providerFingerprint string,
	entries map[string]storage.DailyInsightNarrativeSlot) (*health.DailyInsightSnapshot, *health.DailyInsightAIInsight, clientapi.TodayInsightSlotGeneration, error) {
	hash := health.AIInsightInputHash(input)
	state := clientapi.TodayInsightSlotGeneration{Key: input.Slot, State: storage.DailyInsightStateCold}
	if err := db.UpsertDailyInsightNarrativeSlot(ctx, storage.DailyInsightNarrativeSlot{
		Date: generationSnapshot.Date, Lang: input.Locale, Slot: input.Slot,
		MaterialInputHash: hash, ProviderFingerprint: providerFingerprint,
	}); err != nil {
		return nil, nil, state, err
	}
	entry, found := entries[input.Slot]
	state.FreshForSnapshot = todayInsightNarrativeSlotEntryFresh(entry, found, hash, providerFingerprint)
	if state.FreshForSnapshot && entry.GenerationState != "" {
		state.State = entry.GenerationState
	}
	if state.State == storage.DailyInsightStateReady && (entry.NarrativeInputHash != hash || len(entry.Narrative) == 0) {
		state.State = storage.DailyInsightStateFailed
	}
	var insight *health.DailyInsightAIInsight
	if state.State == storage.DailyInsightStateReady {
		var candidate health.AIInsightSlotResponse
		validationErr := json.Unmarshal(entry.Narrative, &candidate)
		if validationErr == nil {
			insight, validationErr = health.ValidateAIInsightSlot(input, candidate)
		}
		if validationErr == nil && insight == nil {
			// A deliberate provider null is terminal for this exact material.
			// Keep the Server Insight; a later material hash may try again.
			state.State = storage.DailyInsightStateDisabled
		} else if validationErr != nil {
			state.State = storage.DailyInsightStateFailed
			if invalidateErr := db.InvalidateDailyInsightNarrativeSlot(ctx, generationSnapshot.Date, input.Locale, input.Slot, hash, providerFingerprint); invalidateErr != nil {
				log.Printf("today AI insight: invalidate slot %s: %v", input.Slot, invalidateErr)
			}
		} else if applied, applyErr := health.ApplyAIInsightSlot(rendered, input.Slot, insight); applyErr != nil {
			state.State = storage.DailyInsightStateFailed
			log.Printf("today AI insight: apply slot %s: %v", input.Slot, applyErr)
		} else {
			rendered = applied
		}
	}
	if entry.RetryAfter != nil && entry.RetryAfter.After(time.Now()) {
		state.RetryAfterSeconds = int(time.Until(*entry.RetryAfter).Seconds())
	}
	if state.State != storage.DailyInsightStateReady && state.State != storage.DailyInsightStateDisabled {
		if db.AIInsightSlotFrozenForDay(generationSnapshot.Date, input.Locale, input.Slot) {
			// The morning's accepted insight is served from the last-good
			// store; nothing is generating, so clients stop polling.
			state.State, state.FreshForSnapshot, state.RetryAfterSeconds = storage.DailyInsightStateDisabled, true, 0
		} else {
			db.ScheduleAIInsightSlotAsync(generationSnapshot, cfg, input)
		}
	}
	return rendered, insight, state, nil
}

// Retained prose is attached after generation packets and siblings are resolved.
// It cannot become evidence for a replacement opinion or a current action.
func applyLastGoodAIInsights(snapshot *health.DailyInsightSnapshot, retained map[string]storage.LastGoodAIInsight) *health.DailyInsightSnapshot {
	out := snapshot
	for _, slot := range []string{"overall", "sleep", "recovery", "energy"} {
		entry, ok := retained[slot]
		if !ok {
			continue
		}
		var current *health.DailyInsightAIInsight
		if slot == "overall" {
			current = out.AIInsight
		} else {
			for _, domain := range out.Domains {
				if domain.Key == slot {
					current = domain.AIInsight
					break
				}
			}
		}
		display := entry.DisplayInsight()
		if current != nil {
			// Current validated prose wins. Metadata must describe that same text.
			if current.Text != display.Text || entry.Date != snapshot.Date {
				continue
			}
			copy := *current
			copy.SourceDate = entry.Date
			copy.GeneratedAt = display.GeneratedAt
			display = &copy
		}
		if applied, err := health.ApplyAIInsightSlot(out, slot, display); err == nil {
			out = applied
		}
	}
	return out
}
