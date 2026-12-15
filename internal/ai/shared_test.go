package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestSharedInsightSchemas(t *testing.T) {
	for _, id := range []string{ProviderOpenAI, ProviderGemini, "anthropic"} {
		for _, schema := range []*ResponseSchema{aiInsightResponseSchema, nonSleepSchema, aiInsightSafetySchema} {
			t.Run(id+"/"+schema.Name, func(t *testing.T) {
				calls := 0
				client := testHTTPClient(func(r *http.Request) (*http.Response, error) {
					calls++
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Fatal("missing request")
					}
					if id == ProviderOpenAI && (body["store"] != false || body["reasoning"].(map[string]any)["effort"] != "max") {
						t.Fatal("lost OpenAI options")
					}
					return jsonResponse(401, "{}"), nil
				})
				effort := "medium"
				if id == ProviderOpenAI {
					effort = "max"
				}
				_, err := generateShared(WithSingleAttempt(context.Background()), id, client, "", ProviderConfig{APIKey: "test", Model: "test", ReasoningEffort: effort}, GenerationRequest{Prompt: "test", UserPayload: []byte("{}"), ResponseSchema: schema})
				if calls != 1 || err == nil {
					t.Fatalf("calls=%d err=%v", calls, err)
				}
			})
		}
	}
}
func TestReviewRouteUsesSeparateKey(t *testing.T) {
	a, b := &dailyInsightTestProvider{responses: []string{"author"}}, &dailyInsightTestProvider{responses: []string{"review"}}
	p := WithInsightReviewer(a, b, ProviderConfig{APIKey: "review", Model: "review-model"})
	for _, s := range []*ResponseSchema{aiInsightResponseSchema, nonSleepSchema} {
		_, err := p.Generate(context.Background(), ProviderConfig{APIKey: "author"}, GenerationRequest{ResponseSchema: s})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(a.requests) != 1 || len(b.requests) != 1 || a.configs[0].APIKey != "author" || b.configs[0].APIKey != "review" || b.configs[0].Model != "review-model" {
		t.Fatal("wrong reviewer")
	}
}
