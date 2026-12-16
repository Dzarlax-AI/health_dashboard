package ai

import (
	"net/http"
	"testing"
)

func TestServiceClaudeDiscovery(t *testing.T) {
	p := claudeProvider{client: testHTTPClient(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.anthropic.com" || r.URL.Path != "/v1/models" || r.Header.Get("x-api-key") != "synthetic" || r.Header.Get("anthropic-version") == "" || r.Body != nil {
			t.Fatal("unexpected discovery request")
		}
		return jsonResponse(200, `{"data":[{"id":"claude-test","display_name":"Test"},{"id":"other"}]}`), nil
	})}
	models, err := p.ListModels(t.Context(), "synthetic")
	if err != nil || len(models) != 1 || models[0].ID != "claude-test" || models[0].DisplayName != "Test" {
		t.Fatalf("models %v, err %v", models, err)
	}
	if _, err := p.ListModels(t.Context(), ""); err == nil {
		t.Fatal("missing key accepted")
	}
}
