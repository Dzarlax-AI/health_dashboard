package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
)

// The golden file was recorded with go-ai v0.4.0. A change here means the
// request users' texts are generated from has changed; regenerate it
// (UPDATE_WIRE_GOLDEN=1) only when that is intended.
const wireGoldenPath = "testdata/wire_golden.json"

type wireRecord struct {
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
}

func captureWire(t *testing.T, send func(client *http.Client)) wireRecord {
	t.Helper()
	var record wireRecord
	send(testHTTPClient(func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		record = wireRecord{URL: r.URL.String(), Headers: r.Header.Clone(), Body: string(raw)}
		return jsonResponse(401, "{}"), nil
	}))
	if record.Body == "" {
		t.Fatal("no request sent")
	}
	return record
}

func wireRecords(t *testing.T) map[string]wireRecord {
	// Synthetic, so that editing a production schema does not touch the golden
	// file; it carries the keywords those schemas use.
	text := map[string]any{"type": "string", "description": "d"}
	schemas := map[string]*ResponseSchema{
		"none": nil,
		"object": {Name: "wire_v1", Schema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"version", "items", "note"},
			"properties": map[string]any{
				"version": map[string]any{"type": "string", "enum": []string{"v1"}},
				"items":   map[string]any{"type": "array", "items": map[string]any{"anyOf": []any{text, map[string]any{"type": "null"}}}},
				"note": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"text"},
					"properties": map[string]any{"text": text}},
			},
		}},
	}
	type route struct {
		name, provider, model, effort string
		maxTokens                     int
	}
	routes := []route{
		{name: "openai_luna_default", provider: ProviderOpenAI, model: "gpt-5.6-luna"},
		{name: "openai_gpt6_default", provider: ProviderOpenAI, model: "gpt-6-luna", maxTokens: 700},
		{name: "openai_gpt6_max", provider: ProviderOpenAI, model: "gpt-6-luna", effort: "max"},
		{name: "openai_sol_xhigh", provider: ProviderOpenAI, model: "gpt-6.2-sol", effort: "xhigh"},
		{name: "openai_o_high", provider: ProviderOpenAI, model: "o4-mini", effort: "high"},
		{name: "openai_plain", provider: ProviderOpenAI, model: "gpt-4.1", effort: "low"},
		{name: "anthropic_default", provider: ProviderAnthropic, model: "claude-haiku-5-5"},
		{name: "anthropic_none", provider: ProviderAnthropic, model: "claude-haiku-5-5", effort: "none"},
		{name: "anthropic_medium", provider: ProviderAnthropic, model: "claude-sonnet-5-6", effort: "medium"},
		{name: "anthropic_xhigh", provider: ProviderAnthropic, model: "claude-test", effort: "xhigh", maxTokens: 900},
		{name: "gemini_native_25", provider: "gemini_native", model: "gemini-2.5-flash", effort: "low"},
		{name: "gemini_native_3", provider: "gemini_native", model: "gemini-3-flash-preview"},
		{name: "gemini_native_4", provider: "gemini_native", model: "gemini-4-hydrogen", effort: "medium"},
		{name: "gemini_shared_default", provider: ProviderGemini, model: "gemini-3.6-flash"},
		{name: "gemini_shared_medium", provider: ProviderGemini, model: "gemini-4-hydrogen", effort: "medium"},
		{name: "gemini_shared_none", provider: ProviderGemini, model: "gemini-2.5-flash", effort: "none"},
	}
	out := map[string]wireRecord{}
	for _, route := range routes {
		for schemaName, schema := range schemas {
			cfg := ProviderConfig{APIKey: "synthetic-key", Model: route.model, ReasoningEffort: route.effort, MaxOutputTokens: route.maxTokens}
			request := GenerationRequest{Prompt: "system <prompt> & rules", UserPayload: []byte(`{"date":"2026-01-02","steps":1200}`), Language: "sr", ResponseSchema: schema}
			out[route.name+"/"+schemaName] = captureWire(t, func(client *http.Client) {
				ctx := WithSingleAttempt(context.Background())
				var err error
				switch route.provider {
				case ProviderOpenAI:
					_, err = NewOpenAIProvider(client, "").Generate(ctx, cfg, request)
				case ProviderAnthropic:
					_, err = claudeProvider{client: client}.Generate(ctx, cfg, request)
				case ProviderGemini:
					_, err = generateShared(ctx, ProviderGemini, client, "", cfg, request)
				default:
					previous := geminiClient
					geminiClient = client
					defer func() { geminiClient = previous }()
					_, err = GeminiProvider{}.Generate(ctx, cfg, request)
				}
				if err == nil {
					t.Fatal("expected the synthetic 401")
				}
			})
		}
	}
	return out
}

func TestWireRequestsUnchanged(t *testing.T) {
	got := wireRecords(t)
	if os.Getenv("UPDATE_WIRE_GOLDEN") == "1" {
		raw, err := json.MarshalIndent(got, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(wireGoldenPath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(wireGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]wireRecord
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("request count = %d, want %d", len(got), len(want))
	}
	for name, record := range got {
		a, _ := json.Marshal(record)
		b, _ := json.Marshal(want[name])
		if string(a) != string(b) {
			t.Errorf("%s changed:\n got %s\nwant %s", name, a, b)
		}
	}
}
