package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

func TestLabRoutingAndIsolation(t *testing.T) {
	c := defaultInsightLab()
	if !c.valid() {
		t.Fatal("invalid defaults")
	}
	c.Enabled = true
	c.Routes[1].Pair.Author = LabRole{"anthropic", "claude-test", "medium"}
	cfg := AIConfig{Provider: "openai", lab: &c, labKeys: map[string]string{"openai": "test", "anthropic": "test2"}}
	r := cfg.ForInsight("overall", "ru")
	_, author, err := ResolveInsightProviders(r)
	if err != nil || r.letterAuthor(author).Model != "claude-test" {
		t.Fatal(err)
	}
	_, review, err := r.labResolve(true)
	if err != nil || review.Model != "gpt-6-luna" || review.APIKey == author.APIKey {
		t.Fatal("reviewer")
	}
	if cfg.ForInsight("overall", "en").labActive() {
		t.Fatal("unexpected locale")
	}
	sleep := cfg.ForInsight("sleep", "ru")
	before := AIInsightGenerationFingerprint(sleep, "ru")
	c.Routes[1].Pair.Reviewer = LabRole{"gemini", "gemini-4-hydrogen", "low"}
	if before != AIInsightGenerationFingerprint(sleep, "ru") {
		t.Fatal("unrelated slot invalidated")
	}
	if _, _, err = ResolveInsightProviders(r); err == nil {
		t.Fatal("missing reviewer")
	}
}
func TestLabTriggerThresholds(t *testing.T) {
	c := defaultInsightLab()
	now := time.Now()
	old := &labBaseline{Groups: map[string]string{"energy": "a"}, Values: map[string]int{"energy": 70}, At: now, Period: "day"}
	cur := &labBaseline{Groups: map[string]string{"energy": "b"}, Values: map[string]int{"energy": 68}, At: now.Add(time.Minute), Period: "day"}
	check := func(reason string) {
		t.Helper()
		if got := c.decide("overall", old, cur); got.Reason != reason {
			t.Fatal(got)
		}
	}
	check("below_threshold")
	cur.Values["energy"] = 65
	check("interval")
	cur.Groups["workout"] = "tennis"
	check("generate")
	c.Rules[6].Overall = false
	check("interval")
	cur.At = now.Add(time.Hour)
	check("generate")
	cur.Period = "evening"
	if c.decide("overall", old, cur).Event != "evening" {
		t.Fatal("evening")
	}
	if c.decide("overall", cur, cur).Reason != "unchanged" {
		t.Fatal("duplicate")
	}
}
func TestLabOwnerDB(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	enableTestJournal(t, db)
	ctx := t.Context()
	cfg := AIConfig{Provider: ai.ProviderOpenAI, Providers: map[string]AIProviderSettings{"openai": {APIKey: "synthetic-only"}}}
	q := InsightLabRequest{Action: "key", Provider: "anthropic", Key: "synthetic-secret"}
	if _, err := db.InsightLab(ctx, "other", cfg, q); !errors.Is(err, ErrJournalForbidden) {
		t.Fatal("other tenant")
	}
	res, err := db.InsightLab(ctx, "owner", cfg, q)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), q.Key) || db.GetAIConfig(cfg).lab != nil {
		t.Fatal("key disclosure or activation")
	}
	if err = db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.pool.Exec(ctx, `INSERT INTO energy_snapshots(ts_bucket,date,bank,drain_delta,restore_delta,formula_version)
 SELECT now()-interval '4 hours'+i*interval '1 hour',$1,70-i*2,0,0,1 FROM generate_series(0,3) i`, res.Today); err != nil {
		t.Fatal(err)
	}
	if sim, e := db.simulateEnergy(ctx, res.Config, res.Today); e != nil || sim.Changes != 4 || sim.Selected != 2 {
		t.Fatal(sim, e)
	}
	res.Config.Enabled = true
	claude := LabRole{"anthropic", "claude-test", "medium"}
	res.Config.Routes[0].Pair = LabPair{claude, claude}
	cfg = AIConfig{}
	if _, err = db.InsightLab(ctx, "owner", cfg, InsightLabRequest{Action: "apply", Config: &res.Config}); err != nil {
		t.Fatal(err)
	}
	active := db.GetAIConfig(cfg).ForInsight("overall", "ru")
	if !active.labActive() || !db.labCurrent(ctx, active) || !TodayAIInsightGenerationEnabled(db, active) {
		t.Fatal("did not persist")
	}
	for range 2 {
		db.labDecision(ctx, res.Today, "ru", LabDecision{At: time.Now(), Slot: "overall", Event: "energy", Reason: "below_threshold"})
	}
	view, err := db.InsightLab(ctx, "owner", cfg, InsightLabRequest{Action: "read"})
	if err != nil || len(view.Decisions) != 1 {
		t.Fatal(err, len(view.Decisions))
	}
	journal, err := db.InsightJournal(ctx, "owner", InsightJournalQuery{})
	if err != nil || len(journal.Items) > 0 {
		t.Fatal("decision in attempts")
	}
	db.ConfigureInsightJournal("owner", func(context.Context) bool { return false })
	if db.labCurrent(ctx, active) {
		t.Fatal("revoked")
	}
}
func TestLabHistory(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-12-14", Facts: []health.DailyInsightNarrativeFact{{ID: "weekly_history", Statement: "2026-12-08 old; 2026-12-14 new"}, {ID: "history_sleep_min_2026-12-08"}}}
	short := limitLabHistory(in, 2)
	if len(short.Facts) != 1 || short.Facts[0].Statement != "2026-12-14 new" || !strings.Contains(in.Facts[0].Statement, "old") {
		t.Fatal(short)
	}
}

func TestLabRetryUsesCurrentRule(t *testing.T) {
	c := defaultInsightLab()
	cfg := AIConfig{lab: &c, labSlot: "energy"}
	in := health.AIInsightInput{Slot: "energy", Locale: "ru"}
	e := DailyInsightNarrativeSlot{ProviderFingerprint: AIInsightGenerationFingerprint(cfg, "ru"), MaterialInputHash: health.AIInsightInputHash(in)}
	for i, r := range c.Rules {
		if r.Event == "energy" {
			c.Rules[i].Enabled = false
		}
		if r.Event == "workout" {
			c.Rules[i].Minutes = 45
		}
	}
	now := time.Now()
	for _, state := range []string{DailyInsightStateCold, DailyInsightStateFailed} {
		e.GenerationState = state
		if cfg.InsightDecision(in, e, now).Reason != "disabled" {
			t.Fatal(state)
		}
	}
	if c.workoutDecision(now, now.Add(-44*time.Minute), "new").Reason != "interval" || c.workoutDecision(now, now.Add(-45*time.Minute), "new").Reason != "generate" {
		t.Fatal("workout interval")
	}
}

func TestLabPolicyInvalidationAndRetryEvent(t *testing.T) {
	c := defaultInsightLab()
	cfg := AIConfig{lab: &c, labSlot: "overall"}
	in := health.AIInsightInput{Slot: "overall", Locale: "ru", DayPart: "morning"}
	prev := labState(in, time.Now())
	prev.Event = "morning"
	raw, _ := json.Marshal(map[string]any{"lab": prev})
	entry := DailyInsightNarrativeSlot{GenerationState: DailyInsightStateReady, ProviderFingerprint: AIInsightGenerationFingerprint(cfg, "ru"), Narrative: raw}
	c.Rules[0].Days = 2
	if AIInsightGenerationFingerprint(cfg, "ru") == entry.ProviderFingerprint {
		t.Fatal("history not bound")
	}
	if d := cfg.InsightDecision(in, entry, time.Now()); d.Event != "morning" || d.Reason != "generate" {
		t.Fatal(d)
	}
	entry.ProviderFingerprint = AIInsightGenerationFingerprint(cfg, "ru")
	entry.GenerationState = DailyInsightStateFailed
	entry.MaterialInputHash = health.AIInsightInputHash(in)
	entry.Narrative = nil
	if d := cfg.InsightDecision(in, entry, time.Now()); d.Event != "morning" || d.Reason != "generate" {
		t.Fatal(d)
	}
}

func TestServiceClaudeKeyAndProfileOverrides(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	cfg := AIConfig{Provider: ai.ProviderAnthropic, Providers: map[string]AIProviderSettings{
		ai.ProviderAnthropic: {APIKey: "service-only", Model: "claude-test"},
		ai.ProviderOpenAI:    {APIKey: "existing"},
	}}
	_, keys, err := db.labSettings(t.Context(), cfg)
	if err != nil || keys[ai.ProviderAnthropic] != "" || keys[ai.ProviderOpenAI] != "existing" {
		t.Fatal("unexpected lab credential inheritance", err)
	}
	if err := db.SaveSettings(map[string]string{"ai_provider": ai.ProviderOpenAI, labKey(ai.ProviderAnthropic): "lab-only"}); err != nil {
		t.Fatal(err)
	}
	_, keys, err = db.labSettings(t.Context(), cfg)
	if err != nil || keys[ai.ProviderAnthropic] != "lab-only" || cfg.ActiveSettings().APIKey != "service-only" {
		t.Fatal("credential scope changed", err)
	}
	if got := db.GetAIConfig(cfg); got.Provider != ai.ProviderOpenAI || got.ActiveSettings().APIKey != "existing" {
		t.Fatal("lost profile override")
	}
}
