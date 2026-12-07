package dbtmetrics

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// insightPolicyRevision hashes InsightModelsRevision, a newline and the
// canonical JSON of models[semantic_metric_presentation_v1].config.meta.
// health_presentation.insight_policy: the only part of the file the insight_*
// dbt models read (through semantic_metric_presentation_v1). Canonical JSON:
// object keys sorted, no whitespace, integers as integers, other numbers as the
// shortest round-trip decimal with a ".0" when integral, strings escaped without
// HTML escaping. The worker's Python implementation produces identical bytes
// (pinned by a shared test vector).
func insightPolicyRevision(raw []byte) (string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	policy, err := insightPolicyBlock(doc)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := writeCanonical(&out, policy); err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(InsightModelsRevision+"\n"), out.Bytes()...))
	return hex.EncodeToString(sum[:]), nil
}

// InsightPolicyJSON is the insight_policy block of the embedded catalog as JSON:
// the value semantic_metric_presentation_v1 hands to the insight_* dbt models.
// DB tests build the "policy" column of a receipt relation from it.
func InsightPolicyJSON() ([]byte, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(presentationCatalogYAML, &doc); err != nil {
		return nil, err
	}
	policy, err := insightPolicyBlock(doc)
	if err != nil {
		return nil, err
	}
	return json.Marshal(policy)
}

func insightPolicyBlock(doc map[string]any) (any, error) {
	models, _ := doc["models"].([]any)
	for _, m := range models {
		model, _ := m.(map[string]any)
		if model["name"] != "semantic_metric_presentation_v1" {
			continue
		}
		config, _ := model["config"].(map[string]any)
		meta, _ := config["meta"].(map[string]any)
		presentation, _ := meta["health_presentation"].(map[string]any)
		if policy, ok := presentation["insight_policy"]; ok {
			return policy, nil
		}
	}
	return nil, fmt.Errorf("insight_policy block not found")
}

func writeCanonical(out *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(x))
	case int:
		out.WriteString(strconv.Itoa(x))
	case int64:
		out.WriteString(strconv.FormatInt(x, 10))
	case float64:
		s := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eEnN") {
			s += ".0"
		}
		out.WriteString(s)
	case string:
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(x); err != nil {
			return err
		}
		out.Write(bytes.TrimRight(b.Bytes(), "\n"))
	case []any:
		out.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeCanonical(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeCanonical(out, k); err != nil {
				return err
			}
			out.WriteByte(':')
			if err := writeCanonical(out, x[k]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return fmt.Errorf("unsupported policy value %T", v)
	}
	return nil
}
