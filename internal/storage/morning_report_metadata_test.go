package storage

import (
	"encoding/json"
	"strings"
	"testing"

	"health-receiver/internal/ai"
)

func TestMorningReportAIMetadataPreservesExplanationOrigins(t *testing.T) {
	blocks := map[string]string{ai.BlockSynthesis: "Server guidance", ai.BlockSleep: "A short night", ai.BlockRecovery: ""}
	cfg := AIConfig{Provider: ai.ProviderOpenAI, Providers: map[string]AIProviderSettings{ai.ProviderOpenAI: {APIKey: "synthetic-secret-never-archive"}}}
	metadata := MorningReportAIMetadata(cfg, blocks, map[string]string{ai.BlockSleep: "matching-material"})
	var got struct {
		Origins map[string]string `json:"provenance"`
		Hashes  map[string]string `json:"matching_cache_hashes"`
	}
	if err := json.Unmarshal(metadata, &got); err != nil {
		t.Fatal(err)
	}
	if got.Origins[ai.BlockSynthesis] != "deterministic" || got.Origins[ai.BlockSleep] != "model" || got.Origins[ai.BlockRecovery] != "deterministic" || got.Hashes[ai.BlockSleep] != "matching-material" {
		t.Fatalf("unexpected metadata: %s", metadata)
	}
	if strings.Contains(string(metadata), "synthetic-secret-never-archive") {
		t.Fatal("AI credentials leaked into report history")
	}
}
