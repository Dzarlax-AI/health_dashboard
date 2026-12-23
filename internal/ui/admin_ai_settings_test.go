package ui

import (
	"encoding/json"
	"strings"
	"testing"

	"health-receiver/internal/ai"
	"health-receiver/internal/storage"
)

func TestBuildAdminAISettingsUpdatePreservesOrClearsKeyExplicitly(t *testing.T) {
	base := adminAISettingsRequest{
		Provider:        ai.ProviderOpenAI,
		Model:           "gpt-5.6-luna",
		ReasoningEffort: "none",
		MaxOutputTokens: 5000,
	}
	update, err := buildAdminAISettingsUpdate(base)
	if err != nil {
		t.Fatalf("build update: %v", err)
	}
	if _, ok := update["openai_api_key"]; ok {
		t.Fatal("blank API key must preserve the stored key")
	}

	base.ClearAPIKey = true
	update, err = buildAdminAISettingsUpdate(base)
	if err != nil {
		t.Fatalf("build clear update: %v", err)
	}
	if value, ok := update["openai_api_key"]; !ok || value != "" {
		t.Fatalf("explicit clear = %q, present=%v", value, ok)
	}
}

func TestBuildAdminAISettingsUpdateRejectsUnknownProvider(t *testing.T) {
	_, err := buildAdminAISettingsUpdate(adminAISettingsRequest{
		Provider: "missing", MaxOutputTokens: 5000,
	})
	if err == nil {
		t.Fatal("unknown provider returned no error")
	}
}

func TestBuildAdminAISettingsUpdateValidatesTokenBounds(t *testing.T) {
	for _, tokens := range []int{0, 199, 128001} {
		if _, err := buildAdminAISettingsUpdate(adminAISettingsRequest{
			Provider: ai.ProviderOpenAI, MaxOutputTokens: tokens,
		}); err == nil {
			t.Fatalf("max_output_tokens=%d returned no error", tokens)
		}
	}
	for _, tokens := range []int{200, 128000} {
		if _, err := buildAdminAISettingsUpdate(adminAISettingsRequest{
			Provider: ai.ProviderOpenAI, MaxOutputTokens: tokens,
		}); err != nil {
			t.Fatalf("max_output_tokens=%d rejected: %v", tokens, err)
		}
	}
}

func TestBuildAdminAISettingsUpdatePersistsGeminiThinkingLevel(t *testing.T) {
	update, err := buildAdminAISettingsUpdate(adminAISettingsRequest{
		Provider:        ai.ProviderGemini,
		ReasoningEffort: "minimal",
		MaxOutputTokens: 5000,
	})
	if err != nil {
		t.Fatalf("build update: %v", err)
	}
	if got := update[ai.ProviderGemini+"_reasoning_effort"]; got != "minimal" {
		t.Fatalf("reasoning_effort = %q, want minimal", got)
	}
}

func TestBuildAdminAISettingsUpdateRejectsUnsupportedGeminiThinkingLevel(t *testing.T) {
	_, err := buildAdminAISettingsUpdate(adminAISettingsRequest{
		Provider: ai.ProviderGemini, ReasoningEffort: "none", MaxOutputTokens: 5000,
	})
	if err == nil || !strings.Contains(err.Error(), "invalid reasoning_effort") {
		t.Fatalf("error = %v", err)
	}
}

func TestBuildAdminAISettingsUpdateRejectsFlashOnlyThinkingLevelForGemini3Pro(t *testing.T) {
	_, err := buildAdminAISettingsUpdate(adminAISettingsRequest{
		Provider: ai.ProviderGemini, Model: "gemini-3-pro-preview", ReasoningEffort: "minimal", MaxOutputTokens: 5000,
	})
	if err == nil || !strings.Contains(err.Error(), "invalid reasoning_effort") {
		t.Fatalf("error = %v", err)
	}
}

func TestAdminAISettingsPayloadNeverReturnsAPIKeys(t *testing.T) {
	cfg := storage.AIConfig{
		Provider: ai.ProviderOpenAI,
		Providers: map[string]storage.AIProviderSettings{
			ai.ProviderGemini: {APIKey: "gemini-secret", Model: "gemini-2.5-flash"},
			ai.ProviderOpenAI: {APIKey: "openai-secret", Model: "gpt-5.6-luna", ReasoningEffort: "none"},
		},
		MaxOutputTokens: 5000,
	}
	body, err := json.Marshal(adminAISettingsPayload(cfg))
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	text := string(body)
	for _, secret := range []string{"gemini-secret", "openai-secret", `"api_key":`} {
		if strings.Contains(text, secret) {
			t.Fatalf("payload leaked %q: %s", secret, text)
		}
	}
	if !strings.Contains(text, `"configured":true`) {
		t.Fatalf("payload did not retain configured status: %s", text)
	}
}

func TestServiceProviderCatalogAndClaudeSettings(t *testing.T) {
	cfg := storage.AIConfig{Provider: ai.ProviderAnthropic}
	cfg.SetSettingsFor(ai.ProviderAnthropic, storage.AIProviderSettings{APIKey: "synthetic-secret", Model: "claude-test"})
	data := adminAISettingsPayload(cfg)
	seen := map[string]bool{}
	for _, p := range data.Providers {
		seen[p.ID] = true
		if p.Configured != (p.ID == ai.ProviderAnthropic) {
			t.Fatal("incorrect key status")
		}
	}
	for _, id := range []string{ai.ProviderAnthropic, ai.ProviderGemini, ai.ProviderOpenAI} {
		if !seen[id] {
			t.Fatal(id)
		}
	}
	body, _ := json.Marshal(data)
	if strings.Contains(string(body), "synthetic-secret") {
		t.Fatal("key exposed")
	}
	req := adminAISettingsRequest{Provider: ai.ProviderAnthropic, Model: "claude-test", MaxOutputTokens: 5000, ReasoningEffort: "medium"}
	updates, err := buildAdminAISettingsUpdate(req)
	if err != nil || updates["ai_provider"] != "anthropic" || updates["anthropic_model"] != req.Model {
		t.Fatal(err, updates)
	}
	if _, ok := updates["anthropic_api_key"]; ok {
		t.Fatal("key overwritten")
	}
	req.Model = "gemini-test"
	if _, err := buildAdminAISettingsUpdate(req); err == nil {
		t.Fatal("wrong model accepted")
	}
}

func TestAdminAISettingsProvidersWithoutDefaultModel(t *testing.T) {
	for _, id := range []string{ai.ProviderXAI, ai.ProviderDeepSeek, ai.ProviderOpenRouter} {
		req := adminAISettingsRequest{Provider: id, MaxOutputTokens: 5000}
		if _, err := buildAdminAISettingsUpdate(req); err == nil {
			t.Fatalf("%s saved without a model", id)
		}
		req.Model = "some-model"
		if id == ai.ProviderOpenRouter {
			req.Model = "vendor/model:free"
		}
		update, err := buildAdminAISettingsUpdate(req)
		if err != nil || update[id+"_reasoning_effort"] != ai.ReasoningDefault {
			t.Fatal(update, err)
		}
		req.Model = "bad model"
		if _, err := buildAdminAISettingsUpdate(req); err == nil {
			t.Fatalf("%s accepted a bad model ID", id)
		}
		cfg := storage.AIConfig{Provider: id}
		cfg.SetSettingsFor(id, storage.AIProviderSettings{APIKey: "synthetic-secret"})
		if adminAISettingsPayload(cfg).Enabled {
			t.Fatalf("%s enabled without a model", id)
		}
		cfg.SetSettingsFor(id, storage.AIProviderSettings{APIKey: "synthetic-secret", Model: "m"})
		if !cfg.Enabled() {
			t.Fatalf("%s disabled with a model", id)
		}
	}
}
