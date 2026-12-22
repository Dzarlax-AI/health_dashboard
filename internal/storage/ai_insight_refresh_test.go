package storage

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

func TestAIInsightGenerationStatusIgnoresSupersededWorker(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.UpsertDailyInsightNarrativeSlot(ctx, DailyInsightNarrativeSlot{Date: db.Today(), Lang: "en", Slot: "energy", MaterialInputHash: "current", ProviderFingerprint: "fingerprint"}); err != nil {
		t.Fatal(err)
	}
	status := AIGenerationStatus{Pipeline: "today", Date: db.Today(), Lang: "en", Slot: "energy", MaterialHash: "old-material", ProviderFingerprint: "fingerprint", State: DailyInsightStateReady, ReasonCode: "ready"}
	if err := db.saveAIGenerationStatus(ctx, status); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetAIGenerationStatuses(ctx, db.Today(), "en")
	if err != nil || len(got) != 0 {
		t.Fatalf("superseded worker status leaked: %+v %v", got, err)
	}
	status.MaterialHash = "current"
	if err := db.saveAIGenerationStatus(ctx, status); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetAIGenerationStatuses(ctx, db.Today(), "en")
	if err != nil || len(got) != 1 || got[0].ReasonCode != "ready" {
		t.Fatalf("current status missing: %+v %v", got, err)
	}
}

func TestAIInsightBackgroundDiagnosticsDoNotBlockWorker(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "true", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DROP TABLE ai_generation_status`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.EnsureAIGenerationStatusTableContext(context.Background()); err != nil {
			t.Errorf("restore diagnostics table: %v", err)
		}
	}()
	restore := overrideTestDailyInsightDebounce(t, db, time.Millisecond)
	defer restore()
	var calls atomic.Int32
	setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
		calls.Add(1)
		return ai.GenerationResult{}, errors.New("synthetic failure")
	})
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "synthetic-only"}}}
	snapshot := &health.DailyInsightSnapshot{Date: db.Today(), Primary: health.DailyInsight{State: "insight"}, Domains: []health.DailyInsightDomain{{Key: "sleep", DataState: "fresh", Confidence: "final", Insight: health.DailyInsight{State: "insight", Observation: "Observed sleep"}}}, NarrativeFacts: []health.DailyInsightNarrativeFact{{ID: "sleep_fact", Domain: "sleep", Fresh: true, Statement: "Sleep is observed"}}}
	if err := db.ScheduleSnapshotAIInsights(ctx, snapshot, cfg, "en", "test"); err != nil {
		t.Fatalf("diagnostics blocked scheduling: %v", err)
	}
	waitForNarrativeProviderCalls(t, &calls, 1)
	deadline := time.Now().Add(2 * time.Second)
	for {
		entries, err := db.GetDailyInsightNarrativeSlots(snapshot.Date, "en")
		if err != nil {
			t.Fatal(err)
		}
		if entries["sleep"].GenerationState == DailyInsightStateFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker did not finish independently of diagnostics")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAIInsightBackgroundRefreshRunsWithoutRequestAndHonorsBackoff(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"today_insights_b1_preview_enabled": "true", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	restore := overrideTestDailyInsightDebounce(t, db, time.Millisecond)
	defer restore()
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "synthetic-only"}}}
	var calls atomic.Int32
	setTestNarrativeSlotGenerate(t, func(_ context.Context, _ ai.ProviderConfig, request ai.GenerationRequest) (ai.GenerationResult, error) {
		var input health.AIInsightInput
		if err := json.Unmarshal(request.UserPayload, &input); err != nil {
			return ai.GenerationResult{}, err
		}
		// The overall slot starts in the background once sleep has failed; only sleep is under test.
		if input.Slot == "sleep" {
			calls.Add(1)
		}
		return ai.GenerationResult{}, errors.New("synthetic provider failure")
	})
	snapshot := &health.DailyInsightSnapshot{Date: db.Today(), Primary: health.DailyInsight{State: "insight", Observation: "Observed context"}, Domains: []health.DailyInsightDomain{{Key: "sleep", DataState: "fresh", Confidence: "final", Insight: health.DailyInsight{State: "insight", Observation: "Observed sleep"}}}, NarrativeFacts: []health.DailyInsightNarrativeFact{{ID: "sleep_fact", Domain: "sleep", Fresh: true, Statement: "Sleep is observed"}}}
	if err := db.ScheduleSnapshotAIInsights(context.Background(), snapshot, cfg, "en", "derived_refresh"); err != nil {
		t.Fatal(err)
	}
	waitForNarrativeProviderCalls(t, &calls, 1)
	deadline := time.Now().Add(2 * time.Second)
	for {
		entries, err := db.GetDailyInsightNarrativeSlots(snapshot.Date, "en")
		if err != nil {
			t.Fatal(err)
		}
		if entries["sleep"].GenerationState == DailyInsightStateFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background worker did not persist failure")
		}
		time.Sleep(time.Millisecond)
	}
	if err := db.ScheduleSnapshotAIInsights(context.Background(), snapshot, cfg, "en", "lifecycle"); err != nil {
		t.Fatal(err)
	}
	statuses, err := db.GetAIGenerationStatuses(context.Background(), snapshot.Date, "en")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, status := range statuses {
		if status.Slot == "sleep" {
			found = status.ReasonCode == "backoff" && status.LastAttemptAt != nil
		}
	}
	if !found {
		t.Fatalf("missing durable backoff diagnostics: %#v", statuses)
	}
	if calls.Load() != 1 {
		t.Fatal("backoff retried provider")
	}
	snapshot.Date = "2000-01-01"
	if err := db.ScheduleSnapshotAIInsights(context.Background(), snapshot, cfg, "en", "history"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("historical refresh called provider")
	}
}

func TestAIInsightBackgroundNullIsTerminalAndOverallWaitsForDomains(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"today_insights_b1_preview_enabled": "true", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	restore := overrideTestDailyInsightDebounce(t, db, time.Millisecond)
	defer restore()
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "synthetic-only"}}}
	var calls atomic.Int32
	setTestNarrativeSlotGenerate(t, func(_ context.Context, _ ai.ProviderConfig, request ai.GenerationRequest) (ai.GenerationResult, error) {
		calls.Add(1)
		var input health.AIInsightInput
		if err := json.Unmarshal(request.UserPayload, &input); err != nil {
			return ai.GenerationResult{}, err
		}
		payload, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: input.Locale, Slot: input.Slot})
		return ai.GenerationResult{Text: string(payload)}, nil
	})
	snapshot := &health.DailyInsightSnapshot{Date: db.Today(), Primary: health.DailyInsight{State: "insight", Observation: "Observed context"}, Domains: []health.DailyInsightDomain{{Key: "sleep", DataState: "fresh", Confidence: "final", Insight: health.DailyInsight{State: "insight", Observation: "Observed sleep"}}}, NarrativeFacts: []health.DailyInsightNarrativeFact{{ID: "sleep_fact", Domain: "sleep", Fresh: true, Statement: "Sleep is observed"}}}
	snapshot.PersonalFacts = []health.DailyInsightNarrativeFact{{ID: "today_rest", Fresh: true, Statement: "A nap was recorded.", EditorSummary: "A nap was recorded."}}
	waitSlot := func(slot string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			entries, err := db.GetDailyInsightNarrativeSlots(snapshot.Date, "en")
			if err != nil {
				t.Fatal(err)
			}
			if entries[slot].GenerationState == DailyInsightStateReady {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("slot %s not ready", slot)
			}
			time.Sleep(time.Millisecond)
		}
	}
	if err := db.ScheduleSnapshotAIInsights(context.Background(), snapshot, cfg, "en", "derived_refresh"); err != nil {
		t.Fatal(err)
	}
	entries, err := db.GetDailyInsightNarrativeSlots(snapshot.Date, "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, found := entries["overall"]; found {
		t.Fatal("overall scheduled before domain terminal state")
	}
	waitSlot("sleep")
	select {
	case <-db.InsightUpdates():
	case <-time.After(time.Second):
		t.Fatal("domain completion did not wake the overview")
	}
	if err := db.ScheduleSnapshotAIInsights(context.Background(), snapshot, cfg, "en", "lifecycle"); err != nil {
		t.Fatal(err)
	}
	waitSlot("overall")
	if err := db.ScheduleSnapshotAIInsights(context.Background(), snapshot, cfg, "en", "lifecycle"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("intentional null should generate once per eligible slot: %d", calls.Load())
	}
	statuses, err := db.GetAIGenerationStatuses(context.Background(), snapshot.Date, "en")
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range statuses {
		if status.Slot == "overall" || status.Slot == "sleep" {
			if status.ReasonCode != "no_added_value" {
				t.Fatalf("null not explained: %#v", status)
			}
		}
	}
}

func TestAIInsightBackgroundDoesNotReuseLegacyApproval(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	cfg := approvedNarrativeSlotConfig(t, db)
	if err := db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "false", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	if TodayInsightsB1NarrativeMode(db, cfg) != TodayInsightsB1NarrativeModeApproved {
		t.Fatal("fixture did not establish approved mode")
	}
	restore := overrideTestDailyInsightDebounce(t, db, time.Millisecond)
	defer restore()
	var calls atomic.Int32
	setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
		calls.Add(1)
		return ai.GenerationResult{Text: `{"version":"today-ai-insight-v1","locale":"en","slot":"sleep","insight":null}`}, nil
	})
	snapshot := &health.DailyInsightSnapshot{Date: db.Today(), Primary: health.DailyInsight{State: "insight"}, Domains: []health.DailyInsightDomain{{Key: "sleep", DataState: "fresh", Confidence: "final", Insight: health.DailyInsight{State: "insight", Observation: "Observed sleep"}}}, NarrativeFacts: []health.DailyInsightNarrativeFact{{ID: "sleep_fact", Domain: "sleep", Fresh: true, Statement: "Recorded sleep observations"}}}
	if err := db.ScheduleSnapshotAIInsights(context.Background(), snapshot, cfg, "en", "lifecycle"); err != nil {
		t.Fatal(err)
	}
	input, eligible := health.BuildAIInsightInput(snapshot, "en", "sleep", nil)
	if !eligible {
		t.Fatal("fixture is not eligible")
	}
	if TodayAIInsightGenerationEnabled(db, cfg) || db.ScheduleAIInsightSlotAsync(snapshot, cfg, input) {
		t.Fatal("legacy narrative approval authorized independent opinions")
	}
	entries, err := db.GetDailyInsightNarrativeSlots(snapshot.Date, "en")
	if err != nil || len(entries) != 0 || calls.Load() != 0 {
		t.Fatalf("disabled pipeline created work: entries=%d calls=%d err=%v", len(entries), calls.Load(), err)
	}
	if err := db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "true"}); err != nil {
		t.Fatal(err)
	}
	if err := db.ScheduleSnapshotAIInsights(context.Background(), snapshot, cfg, "en", "lifecycle"); err != nil {
		t.Fatal(err)
	}
	waitForNarrativeProviderCalls(t, &calls, 1)
}

func TestAIInsightBackgroundReadsExactCachedOpinion(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	cfg := approvedNarrativeSlotConfig(t, db)
	if err := db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "true"}); err != nil {
		t.Fatal(err)
	}
	snapshot := &health.DailyInsightSnapshot{Date: db.Today(), Primary: health.DailyInsight{State: "insight"}, Domains: []health.DailyInsightDomain{{Key: "sleep", DataState: "fresh", Confidence: "final", Insight: health.DailyInsight{State: "insight", Observation: "Recorded sleep"}}}, NarrativeFacts: []health.DailyInsightNarrativeFact{{ID: "sleep_fact", Domain: "sleep", Fresh: true, Statement: "Sleep observations are recorded."}}}
	input, eligible := health.BuildAIInsightInput(snapshot, "en", "sleep", nil)
	if !eligible {
		t.Fatal("fixture is not eligible")
	}
	hash := health.AIInsightInputHash(input)
	fingerprint := AIInsightGenerationFingerprint(cfg, "en")
	if err := db.UpsertDailyInsightNarrativeSlot(ctx, DailyInsightNarrativeSlot{Date: snapshot.Date, Lang: "en", Slot: "sleep", MaterialInputHash: hash, ProviderFingerprint: fingerprint}); err != nil {
		t.Fatal(err)
	}
	token, err := db.ClaimDailyInsightNarrativeSlotGeneration(ctx, snapshot.Date, "en", "sleep", hash, fingerprint, time.Now())
	if err != nil || token == "" {
		t.Fatalf("lease %q %v", token, err)
	}
	body := json.RawMessage(`{"version":"today-ai-insight-v1","locale":"en","slot":"sleep","insight":{"text":"The recorded observations describe this sleep episode.","fact_ids":["sleep_fact"],"stance":"agree","alternative_action":""}}`)
	if saved, err := db.SaveDailyInsightNarrativeSlot(ctx, snapshot.Date, "en", "sleep", hash, fingerprint, token, body); err != nil || !saved {
		t.Fatalf("save %v %v", saved, err)
	}
	var calls atomic.Int32
	setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
		calls.Add(1)
		return ai.GenerationResult{}, errors.New("must remain read-only")
	})
	got, err := db.CurrentCachedAIInsight(ctx, snapshot, cfg, "en", "sleep")
	if err != nil || got == nil || got.Text != "The recorded observations describe this sleep episode." {
		t.Fatalf("cached opinion not loaded: %+v %v", got, err)
	}
	snapshot.NarrativeFacts[0].Statement = "Changed sleep observations."
	if got, err = db.CurrentCachedAIInsight(ctx, snapshot, cfg, "en", "sleep"); err != nil || got != nil {
		t.Fatal("old material rendered as current")
	}
	snapshot.NarrativeFacts[0].Statement = "Sleep observations are recorded."
	other := cfg
	other.Providers = map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "test-key", Model: "different-model"}}
	if got, err = db.CurrentCachedAIInsight(ctx, snapshot, other, "en", "sleep"); err != nil || got != nil {
		t.Fatal("different provider fingerprint admitted")
	}
	if calls.Load() != 0 {
		t.Fatal("cache reader initiated provider work")
	}
}

func TestAIInsightBackgroundImmediateRetryKeepsLease(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	enableTestJournal(t, db)
	if err := db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "true", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "synthetic-only"}}}
	ctx := t.Context()
	snap := &health.DailyInsightSnapshot{Date: db.Today()}
	input := health.AIInsightInput{Date: snap.Date, Version: health.AIInsightInputVersion, Locale: "en", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{{ID: "sleep_canonical_comparison", EditorSummary: "Sleep was short.", Fresh: true, Domain: "sleep", Statement: "Short sleep."}}}
	hash, fp := health.AIInsightInputHash(input), AIInsightGenerationFingerprint(cfg, "en")
	entry := DailyInsightNarrativeSlot{Date: snap.Date, Lang: "en", Slot: "overall", MaterialInputHash: hash, ProviderFingerprint: fp}
	if err := db.UpsertDailyInsightNarrativeSlot(ctx, entry); err != nil {
		t.Fatal(err)
	}
	author := `{"version":"today-ai-insight-v1","locale":"en","slot":"overall","insight":{"text":"Short sleep is one signal today.","fact_ids":["sleep_canonical_comparison"],"alternative_action":""}}`
	responses := []string{author, `{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["unsupported_fact_or_number"]}`, author, `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`}
	calls := 0
	setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
		if calls == 2 {
			entries, err := db.GetDailyInsightNarrativeSlots(snap.Date, "en")
			if err != nil || entries["overall"].GenerationState != DailyInsightStateGenerating || entries["overall"].RetryAfter != nil {
				t.Fatal("retry left original generation", err)
			}
			if lease, err := db.ClaimDailyInsightNarrativeSlotGeneration(ctx, snap.Date, "en", "overall", hash, fp, db.dailyInsightNow()); err != nil || lease != "" {
				t.Fatal("another worker could claim the retry", err)
			}
		}
		calls++
		return ai.GenerationResult{Text: responses[calls-1]}, nil
	})
	if err := db.EnsureAIInsightSlot(ctx, snap, cfg, input, hash, fp); err != nil {
		t.Fatal(err)
	}
	entries, err := db.GetDailyInsightNarrativeSlots(snap.Date, "en")
	saved := entries["overall"]
	if err != nil || calls != 4 || saved.GenerationState != DailyInsightStateReady || saved.NarrativeInputHash != hash || saved.FailureCount != 0 || saved.RetryAfter != nil {
		t.Fatal("retry not committed", err, calls)
	}
	page, err := db.InsightJournal(ctx, "owner", InsightJournalQuery{})
	if err != nil || len(page.Items) != 2 {
		t.Fatal("expected both attempts", err, len(page.Items))
	}
	first, last := page.Items[0], page.Items[1]
	if first.Outcome != "rejected" || first.Reason != "unsupported_fact_or_number" || last.Outcome != "saved" || first.RunID != last.RunID || first.Text != "" || len(first.Facts) != 0 {
		t.Fatal("incorrect retry summary")
	}
	detail, err := db.InsightJournal(ctx, "owner", InsightJournalQuery{ID: first.ID})
	if err != nil || len(detail.Items) != 1 || detail.Items[0].Text != "Short sleep is one signal today." || len(detail.Items[0].Facts) != 1 {
		t.Fatal("private retry detail missing", err)
	}
}

func TestAIInsightReviewIdentityAndBudget(t *testing.T) {
	cfg := AIConfig{Provider: ai.ProviderGemini, MaxOutputTokens: 5000, Providers: map[string]AIProviderSettings{
		ai.ProviderGemini: {APIKey: "test", Model: "gemini-3-flash-preview", ReasoningEffort: "medium"},
		ai.ProviderOpenAI: {APIKey: "review-test"},
	}}
	initial := AIInsightGenerationFingerprint(cfg, "ru")
	cfg.ReviewProvider, cfg.ReviewModel, cfg.ReviewReasoning = ai.ProviderOpenAI, "gpt-6-luna", "medium"
	fp := AIInsightGenerationFingerprint(cfg, "ru")
	if fp == initial {
		t.Fatal("reviewer missing from identity")
	}
	_, author, err := ResolveInsightProviders(cfg)
	if err != nil || author.MaxOutputTokens != ai.TodayWriterMaxTokens {
		t.Fatal(err, author.MaxOutputTokens)
	}
	cfg.SetSettingsFor(ai.ProviderOpenAI, AIProviderSettings{APIKey: "rotated"})
	if fp != AIInsightGenerationFingerprint(cfg, "ru") {
		t.Fatal("secret in fingerprint")
	}
	cfg.ReviewReasoning = "low"
	if fp == AIInsightGenerationFingerprint(cfg, "ru") {
		t.Fatal("reasoning not bound")
	}
	cfg.MaxOutputTokens = 2000
	_, author, err = ResolveInsightProviders(cfg)
	if err != nil || author.MaxOutputTokens != 2000 {
		t.Fatal("admin limit ignored")
	}
	cfg.SetSettingsFor(ai.ProviderOpenAI, AIProviderSettings{})
	if _, _, err = ResolveInsightProviders(cfg); err == nil {
		t.Fatal("missing reviewer key did not block")
	}
}

func TestLetterTenantRoute(t *testing.T) {
	cfg := AIConfig{Provider: ai.ProviderOpenAI, Providers: map[string]AIProviderSettings{ai.ProviderOpenAI: {APIKey: "fixture", Model: "gpt-6-luna", ReasoningEffort: "medium"}}}
	ru, en := AIInsightGenerationFingerprint(cfg, "ru"), AIInsightGenerationFingerprint(cfg, "en")
	if cfg.useLetter("ru") {
		t.Fatal("letter on by default")
	}
	cfg.LetterEnabled = true
	if !cfg.useLetter("ru") || cfg.useLetter("sr") || cfg.useLetter("en") || ru == AIInsightGenerationFingerprint(cfg, "ru") || en != AIInsightGenerationFingerprint(cfg, "en") {
		t.Fatal("locale or cache boundary")
	}
	cfg.Provider = ai.ProviderGemini
	if cfg.useLetter("ru") {
		t.Fatal("unexpected provider change")
	}
}

func TestLetterUsesResolvedWriterLimit(t *testing.T) {
	cfg := AIConfig{LetterEnabled: true, Provider: ai.ProviderOpenAI, Providers: map[string]AIProviderSettings{ai.ProviderOpenAI: {APIKey: "fixture", Model: "gpt-6-luna", ReasoningEffort: "medium"}}}
	for configured, want := range map[int]int{0: ai.DailyInsightMaxTokens, 1024: 1024, 3000: 3000, 5000: ai.TodayWriterMaxTokens} {
		cfg.MaxOutputTokens = configured
		_, author, err := ResolveInsightProviders(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := letterConfig(author); got.MaxOutputTokens != want || got.Model != "gpt-6-luna" || got.ReasoningEffort != "medium" {
			t.Fatalf("configured %d, resolved %d, expected %d", configured, got.MaxOutputTokens, want)
		}
	}
}
