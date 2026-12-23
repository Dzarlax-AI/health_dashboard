package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func testSchemas() []*ResponseSchema {
	return []*ResponseSchema{
		aiInsightResponseSchema, aiInsightSafetySchema, nonSleepSchema, copySchema, conclusionSchema, phrasingResponseSchema,
		dailyInsightNarrativeSlotResponseSchema, dailyInsightNarrativeSafetyReviewResponseSchema, insightBundleResponseSchema,
		insightBundleSchema(true, &health.MorningInsightEvidence{Date: "2026-01-02", PreliminaryOptions: &health.PreliminaryMorningInsightOptions{
			Activity: []health.MorningInsightOption{{ID: "a1"}}, Recovery: []health.MorningInsightOption{{ID: "r1"}},
		}}),
	}
}

const responsesOK = `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"{\"ok\":true}"}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}`
const chatOK = `{"choices":[{"finish_reason":"stop","message":{"content":"{\"ok\":true}"}}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`

var catalogProviderCases = []struct {
	id, model, effort, path, reply string
}{
	{ProviderXAI, "grok-4.7", "high", "/responses", responsesOK},
	{ProviderDeepSeek, "deepseek-flash", "low", "/responses", responsesOK},
	{ProviderOpenRouter, "~vendor/model:free", "high", "/chat/completions", chatOK},
}

func TestCatalogProvidersGenerate(t *testing.T) {
	for _, tc := range catalogProviderCases {
		for _, effort := range []string{ReasoningDefault, "", tc.effort} {
			for _, schema := range testSchemas() {
				var body map[string]any
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != tc.path || r.Header.Get("Authorization") != "Bearer synthetic-key" {
						t.Errorf("%s: path=%s", tc.id, r.URL.Path)
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					_, _ = io.WriteString(w, tc.reply)
				}))
				result, err := newCatalogProvider(tc.id, server.Client(), server.URL).Generate(context.Background(),
					ProviderConfig{APIKey: "synthetic-key", Model: tc.model, ReasoningEffort: effort},
					GenerationRequest{Prompt: "p", UserPayload: []byte("{}"), ResponseSchema: schema})
				server.Close()
				if err != nil || result.Text != `{"ok":true}` || result.Attempts != 1 || result.InputTokens != 5 || result.OutputTokens != 2 {
					t.Fatalf("%s/%s: result=%+v err=%v", tc.id, schema.Name, result, err)
				}
				if body["model"] != tc.model {
					t.Fatalf("%s: model=%v", tc.id, body["model"])
				}
				limit, format := body["max_output_tokens"], body["text"]
				if tc.id == ProviderOpenRouter {
					limit, format = body["max_tokens"], body["response_format"]
				}
				if limit != float64(DefaultMaxOutputTokens) || format == nil {
					t.Fatalf("%s: limit=%v format=%v", tc.id, limit, format)
				}
				reasoning, sent := body["reasoning"].(map[string]any)
				if effort == tc.effort {
					if !sent || reasoning["effort"] != effort {
						t.Fatalf("%s: reasoning=%v", tc.id, body["reasoning"])
					}
				} else if _, present := body["reasoning"]; present {
					t.Fatalf("%s: effort %q sent reasoning", tc.id, effort)
				}
			}
		}
	}
}

func TestCatalogProvidersGuards(t *testing.T) {
	for _, tc := range catalogProviderCases {
		calls := 0
		client := testHTTPClient(func(*http.Request) (*http.Response, error) {
			calls++
			return jsonResponse(200, tc.reply), nil
		})
		provider := newCatalogProvider(tc.id, client, "")
		d := provider.Descriptor()
		if d.DefaultModel != "" || d.DefaultReasoning != ReasoningDefault {
			t.Fatalf("descriptor=%+v", d)
		}
		for _, cfg := range []ProviderConfig{{APIKey: "k"}, {Model: tc.model}} {
			if _, err := provider.Generate(context.Background(), cfg, GenerationRequest{UserPayload: []byte("{}")}); err == nil {
				t.Fatalf("%s accepted %+v", tc.id, cfg.Model)
			}
		}
		if _, err := provider.Generate(context.Background(), ProviderConfig{APIKey: "k", Model: tc.model},
			GenerationRequest{UserPayload: []byte(`{"facts":[{"id":"symptom_fatigue"}]}`)}); err == nil {
			t.Fatalf("%s sent a sensitive payload", tc.id)
		}
		if _, err := provider.ListModels(context.Background(), " "); err == nil {
			t.Fatal("listed without a key")
		}
		if calls != 0 {
			t.Fatalf("%s made %d requests", tc.id, calls)
		}
	}
}

func TestCatalogProvidersRefuseRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("redirect followed") }))
	defer target.Close()
	server := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	defer server.Close()
	for _, tc := range catalogProviderCases {
		provider := newCatalogProvider(tc.id, &http.Client{Timeout: time.Second}, server.URL)
		if _, err := provider.Generate(context.Background(), ProviderConfig{APIKey: "k", Model: tc.model}, GenerationRequest{UserPayload: []byte("{}")}); err == nil {
			t.Fatal("redirect accepted")
		}
		if _, err := provider.ListModels(context.Background(), "k"); err == nil {
			t.Fatal("redirect accepted")
		}
	}
}

func TestCatalogProvidersListModels(t *testing.T) {
	for _, tc := range []struct{ id, path string }{{ProviderXAI, "/models"}, {ProviderDeepSeek, "/models"}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != tc.path || r.Header.Get("Authorization") != "Bearer synthetic-key" {
				t.Errorf("%s %s", r.Method, r.URL.Path)
			}
			_, _ = io.WriteString(w, `{"data":[{"id":"one"},{"id":"bad id"},{"id":"two"}]}`)
		}))
		got, err := newCatalogProvider(tc.id, server.Client(), server.URL).ListModels(context.Background(), "synthetic-key")
		server.Close()
		if err != nil || !slices.Equal(got, []Model{{ID: "one", DisplayName: "one"}, {ID: "two", DisplayName: "two"}}) {
			t.Fatalf("%s: %v %v", tc.id, got, err)
		}
	}
}

func TestOpenRouterListModelsPages(t *testing.T) {
	var offsets []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models/user" || r.Header.Get("Authorization") != "Bearer synthetic-key" {
			t.Errorf("path=%s", r.URL.Path)
		}
		offset := r.URL.Query().Get("offset")
		offsets = append(offsets, offset)
		if offset == "" {
			_, _ = io.WriteString(w, `{"data":[{"id":"a/one","name":"One"}],"links":{"next":"/models/user?offset=1"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"~b/two:free"}],"links":{"next":null}}`)
	}))
	defer server.Close()
	got, err := newCatalogProvider(ProviderOpenRouter, server.Client(), server.URL).ListModels(context.Background(), "synthetic-key")
	if err != nil || !slices.Equal(got, []Model{{ID: "a/one", DisplayName: "One"}, {ID: "~b/two:free", DisplayName: "~b/two:free"}}) {
		t.Fatal(got, err)
	}
	if !slices.Equal(offsets, []string{"", "1"}) {
		t.Fatal(offsets)
	}
}

func TestOpenRouterListModelsPageCap(t *testing.T) {
	calls := 0
	client := testHTTPClient(func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Context().Deadline(); !ok {
			t.Error("no overall deadline")
		}
		calls++
		return jsonResponse(200, `{"data":[{"id":"a/m"}],"links":{"next":"/models/user?offset=`+strconv.Itoa(calls)+`"}}`), nil
	})
	got, err := newCatalogProvider(ProviderOpenRouter, client, "").ListModels(context.Background(), "k")
	// Offsets grow with every page, so only the cap ends the loop.
	if err != nil || calls != maxModelPages || len(got) != maxModelPages {
		t.Fatal(calls, len(got), err)
	}
}

func TestReasoningEffortsFor(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            []string
	}{
		{ProviderXAI, "unknown-model", []string{"default"}},
		{ProviderOpenRouter, "a/b", []string{"default"}},
		{ProviderOpenAI, "gpt-6.2-sol", []string{"default"}}, // catalogued, efforts unknown
		{ProviderGemini, "gemini-decision-1", []string{"default"}},
		{ProviderDeepSeek, "deepseek-flash", []string{"default", "none", "low", "high", "max"}},
		{ProviderAnthropic, "claude-sonnet-5-6", []string{"default", "low", "medium", "high", "xhigh", "max"}},
		{ProviderGemini, "gemini-3.6-flash", []string{"default", "minimal", "low", "medium", "high"}},
		{ProviderGemini, "gemini-4-neon", []string{"default", "low", "medium", "high"}},
		{"missing", "m", []string{"default"}},
	} {
		if got := ReasoningEffortsFor(tc.provider, tc.model); !slices.Equal(got, tc.want) {
			t.Errorf("%s/%s = %v, want %v", tc.provider, tc.model, got, tc.want)
		}
	}
	for _, d := range ProviderDescriptors() {
		for _, model := range []string{"", "unknown", "gemini-3-pro-preview"} {
			if !ValidReasoningEffortForProviderModel(d.ID, model, ReasoningDefault) {
				t.Errorf("%s/%s rejects default", d.ID, model)
			}
		}
		for _, effort := range d.ReasoningEfforts {
			if d.ID != ProviderGemini && !ValidReasoningEffortForProviderModel(d.ID, "unknown", effort) {
				t.Errorf("%s rejects %s", d.ID, effort)
			}
		}
	}
	if ValidReasoningEffortForProviderModel(ProviderXAI, "unknown", "high") || ValidReasoningEffortForProviderModel(ProviderXAI, "grok-4.7", "max") {
		t.Error("uncatalogued level accepted")
	}
}

func TestDefaultReasoningIsOmittedOnExistingRoutes(t *testing.T) {
	for name, send := range map[string]func(*http.Client, ProviderConfig){
		"openai": func(client *http.Client, c ProviderConfig) {
			c.Model = "gpt-6-luna"
			_, _ = NewOpenAIProvider(client, "").Generate(context.Background(), c, GenerationRequest{UserPayload: []byte("{}")})
		},
		"anthropic": func(client *http.Client, c ProviderConfig) {
			c.Model = "claude-sonnet-5-6"
			_, _ = claudeProvider{client: client}.Generate(context.Background(), c, GenerationRequest{UserPayload: []byte("{}")})
		},
		"gemini": func(client *http.Client, c ProviderConfig) {
			previous := geminiClient
			geminiClient = client
			defer func() { geminiClient = previous }()
			c.Model = "gemini-3-flash-preview"
			_, _ = GeminiProvider{}.Generate(context.Background(), c, GenerationRequest{UserPayload: []byte("{}")})
		},
		"gemini_shared": func(client *http.Client, c ProviderConfig) {
			c.Model = "gemini-3.6-flash"
			_, _ = generateShared(context.Background(), ProviderGemini, client, "", c, GenerationRequest{UserPayload: []byte("{}")})
		},
	} {
		body := ""
		send(testHTTPClient(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			return jsonResponse(401, "{}"), nil
		}), ProviderConfig{APIKey: "k", ReasoningEffort: ReasoningDefault})
		for _, field := range []string{`"reasoning"`, `"thinking"`, `"thinkingConfig"`, `"effort"`, ReasoningDefault} {
			if body == "" || strings.Contains(body, field) {
				t.Errorf("%s: %s in %q", name, field, body)
			}
		}
	}
}

func TestValidModelID(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{
		{ProviderOpenRouter, "vendor/model", true},
		{ProviderOpenRouter, "vendor/model:free", true},
		{ProviderOpenRouter, "~vendor/model-latest", true},
		{ProviderOpenRouter, "a/b/c", false},
		{ProviderOpenRouter, "/b", false},
		{ProviderOpenRouter, "a/", false},
		{ProviderOpenAI, "gpt-6-luna", true},
		{ProviderOpenAI, "ft:gpt-4.1-mini:org::id", true},
		{ProviderOpenAI, "vendor/model", false},
		{ProviderXAI, "ft:a/b", false},
		{ProviderGemini, "models/gemini-2.5-flash", false},
		{ProviderAnthropic, "claude-haiku-5-5", true},
		{ProviderDeepSeek, "", false},
		{ProviderDeepSeek, "a b", false},
		{ProviderDeepSeek, "a\nb", false},
		{ProviderDeepSeek, "a\x00b", false},
		{ProviderDeepSeek, strings.Repeat("a", 128), true},
		{ProviderDeepSeek, strings.Repeat("a", 129), false},
	} {
		if got := ValidModelID(tc.provider, tc.model); got != tc.want {
			t.Errorf("ValidModelID(%s, %q) = %v", tc.provider, tc.model, got)
		}
	}
}

func TestJournalPricing(t *testing.T) {
	cost := func(provider, model string, input int64) (*float64, string) {
		p, err := GetProvider(provider)
		if err != nil {
			t.Fatal(err)
		}
		s := journalStage(p, ProviderConfig{Model: model}, GenerationResult{Attempts: 1, InputTokens: input, CachedInputTokens: 1000, OutputTokens: 2000}, nil)
		return s.CostUSD, s.Tariff
	}
	for _, tc := range []struct {
		provider, model, tariff string
		input                   int64
		want                    float64
	}{
		{ProviderOpenAI, "gpt-6-luna", tariffInsightProbe, 11000, (10000*.10 + 1000*.01 + 2000*.50) / 1e6},
		{ProviderOpenAI, "gpt-6.1-terra", tariffInsightProbe, 11000, (10000*1 + 1000*.05 + 2000*5) / 1e6},
		{ProviderOpenAI, "gpt-6.2-sol", tariffInsightProbe, 11000, (10000*2 + 1000*.10 + 2000*10) / 1e6},
		{ProviderGemini, "gemini-4-hydrogen", tariffInsightProbe, 11000, (10000*1.5 + 1000*.075 + 2000*7.5) / 1e6},
		{ProviderAnthropic, "claude-haiku-5-5", tariffClaude, 100000, (99000*.10 + 1000*.01 + 2000*.50) / 1e6},
		{ProviderAnthropic, "claude-sonnet-5-6", tariffClaude, 200000, (199000*2 + 1000*.10 + 2000*10) / 1e6},
	} {
		got, tariff := cost(tc.provider, tc.model, tc.input)
		if got == nil || *got-tc.want > 1e-12 || tc.want-*got > 1e-12 || tariff != tc.tariff {
			t.Errorf("%s: cost=%v tariff=%s", tc.model, got, tariff)
		}
	}
	for _, got := range []func() (*float64, string){
		func() (*float64, string) { return cost(ProviderAnthropic, "claude-haiku-5-5", 100001) },
		func() (*float64, string) { return cost(ProviderAnthropic, "claude-test", 11000) },
		func() (*float64, string) { return cost(ProviderXAI, "gpt-6-luna", 11000) },
	} {
		if c, tariff := got(); c != nil || tariff != "" {
			t.Error("unexpected cost", *c, tariff)
		}
	}
}

func TestFailureReasons(t *testing.T) {
	claude := func(stop string) error {
		client := testHTTPClient(func(*http.Request) (*http.Response, error) {
			return jsonResponse(200, `{"type":"message","stop_reason":"`+stop+`","content":[{"type":"text","text":"{"}]}`), nil
		})
		_, err := claudeProvider{client: client}.Generate(context.Background(), ProviderConfig{APIKey: "k", Model: "claude-haiku-5-5"},
			GenerationRequest{UserPayload: []byte("{}"), ResponseSchema: copySchema})
		return err
	}
	native := func(body string) error {
		previous := geminiClient
		defer func() { geminiClient = previous }()
		geminiClient = testHTTPClient(func(*http.Request) (*http.Response, error) { return jsonResponse(200, body), nil })
		_, err := GeminiProvider{}.Generate(context.Background(), ProviderConfig{APIKey: "k"}, GenerationRequest{UserPayload: []byte("{}")})
		return err
	}
	all := []error{ErrRefused, ErrIncomplete, ErrTruncated, ErrSchemaEnforcement}
	const incomplete = "incomplete response: did not finish cleanly"
	for _, tc := range []struct {
		name, message string
		err           error
		want          []error
	}{
		{"refusal", "prompt blocked or refused", claude("refusal"), []error{ErrRefused}},
		{"schema", incomplete, claude("schema_enforcement_failed"), []error{ErrIncomplete, ErrSchemaEnforcement}},
		{"truncated", incomplete, claude("max_tokens"), []error{ErrIncomplete, ErrTruncated}},
		{"other", incomplete, claude("something_new"), []error{ErrIncomplete}},
		{"gemini truncated", "gemini response did not finish cleanly: MAX_TOKENS", native(`{"candidates":[{"finishReason":"MAX_TOKENS"}]}`), []error{ErrIncomplete, ErrTruncated}},
		{"gemini safety", "gemini response did not finish cleanly: SAFETY", native(`{"candidates":[{"finishReason":"SAFETY"}]}`), []error{ErrRefused}},
		{"gemini blocked", "gemini prompt blocked: OTHER", native(`{"promptFeedback":{"blockReason":"OTHER"}}`), []error{ErrRefused}},
	} {
		if tc.err == nil || tc.err.Error() != tc.message {
			t.Errorf("%s: %v", tc.name, tc.err)
		}
		for _, reason := range all {
			if errors.Is(tc.err, reason) != slices.Contains(tc.want, reason) {
				t.Errorf("%s: errors.Is(%v) wrong", tc.name, reason)
			}
		}
	}
}
