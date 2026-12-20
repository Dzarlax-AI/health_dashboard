package ui

import (
	"encoding/json"
	"log"
	"slices"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// Preserve the response slot order. Only overall controls the day story.
func applyTodayAIInsights(resp *clientapi.TodayInsightsResponse, rendered *health.DailyInsightSnapshot, slots []clientapi.TodayInsightSlotGeneration) {
	resp.DailyInsightSnapshot = rendered
	resp.Generation.NarrativeMode = storage.TodayInsightsB1NarrativeModePreview
	for _, slot := range slots {
		if slot.Key == health.DailyInsightNarrativeOverallSlot {
			resp.Generation.State = slot.State
			resp.Generation.RetryAfterSeconds = slot.RetryAfterSeconds
		}
		for i := range resp.Generation.Slots {
			if resp.Generation.Slots[i].Key == slot.Key {
				resp.Generation.Slots[i] = slot
				break
			}
		}
	}
}

// Apply only after resolving the slots against the original snapshot.
func applyConclusionInsights(resp *clientapi.TodayInsightsResponse, readinessTip string) {
	if resp.Verdict == nil || resp.Verdict.Conclusion == "" {
		return
	}
	snapshot := *resp.DailyInsightSnapshot
	snapshot.AIInsight = nil
	snapshot.Primary.Observation = resp.Verdict.Reason
	if step := snapshot.Primary.NextStep; step != nil {
		next := *step
		next.Text = resp.Verdict.Title
		snapshot.Primary.NextStep = &next
	}
	var hidden []string
	snapshot.Domains = slices.Clone(snapshot.Domains)
	for i := range snapshot.Domains {
		d := &snapshot.Domains[i]
		switch d.Key {
		case "energy":
			d.Insight.Observation, d.Insight.NextStep = d.Summary, nil
		case "recovery":
			// An unknown band can fall back to a workout tip.
			if readinessTip != "" && d.Insight.Observation == readinessTip {
				d.Insight.Observation = d.Summary
			}
		}
		// An opinion describes its section. One that argues with the older
		// decision or offers another action would be a second advice.
		if ai := d.AIInsight; ai != nil && (ai.AlternativeAction != "" || ai.Stance == "disagree" || ai.Stance == "qualify") {
			d.AIInsight = nil
			hidden = append(hidden, d.Key)
		}
	}
	resp.DailyInsightSnapshot = &snapshot
	for i, slot := range resp.Generation.Slots {
		if slices.Contains(hidden, slot.Key) {
			resp.Generation.Slots[i] = clientapi.TodayInsightSlotGeneration{Key: slot.Key, State: storage.DailyInsightStateDisabled, FreshForSnapshot: resp.Generation.FreshForSnapshot}
		}
	}
	// Only the overall slot follows the conclusion's wording.
	if resp.Generation.NarrativeMode != storage.TodayInsightsB1NarrativeModePreview {
		return
	}
	state := clientapi.TodayInsightSlotGeneration{Key: health.DailyInsightNarrativeOverallSlot, State: resp.Verdict.WordingState,
		FreshForSnapshot: resp.Generation.FreshForSnapshot}
	if state.State == storage.DailyInsightStateCold || state.State == storage.DailyInsightStateGenerating {
		state.RetryAfterSeconds = todayUpdatingRetrySeconds
	}
	applyTodayAIInsights(resp, resp.DailyInsightSnapshot, []clientapi.TodayInsightSlotGeneration{state})
}

// labelConclusionWording marks the story as worded by AI. Clients accept the mark
// only when ai_insight repeats the story text. Clients that load Today in parts
// would show that repeat as a second card, so they get the text without the mark.
func labelConclusionWording(resp *clientapi.TodayInsightsResponse) {
	story := resp.DayStory
	if story == nil || resp.Generation.State != storage.DailyInsightStateReady || resp.Verdict.WordingState != storage.DailyInsightStateReady {
		return
	}
	story.AI = true
	snapshot := *resp.DailyInsightSnapshot
	snapshot.AIInsight = &health.DailyInsightAIInsight{SourceDate: snapshot.Date, Text: story.Text, FactIDs: []string{}, EvidenceIDs: []string{}}
	resp.DailyInsightSnapshot = &snapshot
}

// resolveTodayAIInsights keeps the provider packet separate from the rendered
// snapshot. Domain opinions settle first; overall sees the accepted siblings
// or explicit fallback markers and is re-keyed when a late sibling changes.
func resolveTodayAIInsights(snapshot *health.DailyInsightSnapshot, lang, providerFingerprint string, entries map[string]storage.DailyInsightNarrativeSlot) (*health.DailyInsightSnapshot, []clientapi.TodayInsightSlotGeneration, error) {
	return resolveRoutedInsights(snapshot, lang, entries, func(in health.AIInsightInput) (health.AIInsightInput, string, bool) {
		return in, providerFingerprint, true
	})
}
func resolveRoutedInsights(snapshot *health.DailyInsightSnapshot, lang string, entries map[string]storage.DailyInsightNarrativeSlot, route func(health.AIInsightInput) (health.AIInsightInput, string, bool)) (*health.DailyInsightSnapshot, []clientapi.TodayInsightSlotGeneration, error) {
	var err error
	rendered := snapshot
	states := make([]clientapi.TodayInsightSlotGeneration, 0, 4)
	siblings := make([]health.AIInsightSibling, 0, 3)
	allDomainsTerminal := true
	for _, slot := range []string{"sleep", "recovery", "energy"} {
		input, eligible := health.BuildAIInsightInput(snapshot, lang, slot, nil)
		input, providerFingerprint, active := route(input)
		if !eligible || !active {
			states = append(states, clientapi.TodayInsightSlotGeneration{Key: slot, State: storage.DailyInsightStateDisabled, FreshForSnapshot: true})
			siblings = append(siblings, health.AIInsightSibling{Slot: slot, State: storage.DailyInsightStateDisabled})
			continue
		}
		var insight *health.DailyInsightAIInsight
		var state clientapi.TodayInsightSlotGeneration
		rendered, insight, state, err = resolveOneTodayAIInsight(rendered, input, providerFingerprint, entries)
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
	if !allDomainsTerminal && len(input.Siblings) > 0 {
		states = append(states, clientapi.TodayInsightSlotGeneration{Key: health.DailyInsightNarrativeOverallSlot, State: storage.DailyInsightStateCold, FreshForSnapshot: false})
		return rendered, states, nil
	}
	input, providerFingerprint, active := route(input)
	if !active {
		states = append(states, clientapi.TodayInsightSlotGeneration{Key: input.Slot, State: storage.DailyInsightStateDisabled, FreshForSnapshot: true})
		return rendered, states, nil
	}
	var state clientapi.TodayInsightSlotGeneration
	rendered, _, state, err = resolveOneTodayAIInsight(rendered, input, providerFingerprint, entries)
	if err != nil {
		return nil, nil, err
	}
	if ai := rendered.AIInsight; ai != nil && (ai.AlternativeAction != "" || ai.Stance == "disagree" || ai.Stance == "qualify") {
		rendered.AIInsight = nil
		state.State = storage.DailyInsightStateDisabled
	}
	states = append(states, state)

	return rendered, states, nil
}

func resolveOneTodayAIInsight(rendered *health.DailyInsightSnapshot,
	input health.AIInsightInput, providerFingerprint string,
	entries map[string]storage.DailyInsightNarrativeSlot) (*health.DailyInsightSnapshot, *health.DailyInsightAIInsight, clientapi.TodayInsightSlotGeneration, error) {
	hash := health.AIInsightInputHash(input)
	state := clientapi.TodayInsightSlotGeneration{Key: input.Slot, State: storage.DailyInsightStateCold}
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
		} else if applied, applyErr := health.ApplyAIInsightSlot(rendered, input.Slot, insight); applyErr != nil {
			state.State = storage.DailyInsightStateFailed
			log.Printf("today AI insight: apply slot %s: %v", input.Slot, applyErr)
		} else {
			rendered = applied
		}
	}
	if state.FreshForSnapshot && entry.RetryAfter != nil && entry.RetryAfter.After(time.Now()) {
		state.RetryAfterSeconds = int(time.Until(*entry.RetryAfter).Seconds())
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
