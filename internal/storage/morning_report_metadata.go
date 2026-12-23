package storage

import (
	"encoding/json"

	"health-receiver/internal/ai"
)

// MorningReportAIMetadata describes only admitted text, without credentials or
// raw records. The verdict and the advice are the server's own words.
func MorningReportAIMetadata(cfg AIConfig, blocks, hashes map[string]string) json.RawMessage {
	provenance := map[string]string{}
	for _, key := range ai.GeneratedBlockOrder {
		provenance[key] = "deterministic"
		if blocks[key] != "" {
			provenance[key] = "model"
		}
	}
	provenance[ai.BlockSynthesis], provenance[ai.BlockRecommendation] = "deterministic", "deterministic"
	var fingerprint ai.GenerationFingerprint
	if len(blocks) > 0 {
		_, _, fingerprint, _ = morningGenerationConfig(cfg)
	}
	metadata, _ := json.Marshal(map[string]any{"format_revision": "morning-domains-v2", "accepted_blocks": blocks, "matching_cache_hashes": hashes, "provenance": provenance, "generation": fingerprint})
	return metadata
}
