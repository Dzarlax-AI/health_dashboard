package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/Dzarlax-AI/go-ai"

	"health-receiver/internal/accessauth"
	"health-receiver/internal/ai"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

type fakeAIStore struct {
	mu     sync.Mutex
	values map[string]string
	err    error
	// afterLoad runs once, between the next load and its caller.
	afterLoad func()
}

func (s *fakeAIStore) LoadAllGlobalSettings(context.Context) (map[string]string, error) {
	s.mu.Lock()
	out, err, hook := maps.Clone(s.values), s.err, s.afterLoad
	s.afterLoad = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return out, err
}
func (s *fakeAIStore) SaveGlobalSettings(_ context.Context, kv map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.Copy(s.values, kv)
	return nil
}

type fakeAIProvider struct {
	ai.Provider // the real descriptor
	answer      *string
	err         *error
	keys        *[]string
}

func (p fakeAIProvider) Generate(_ context.Context, c ai.ProviderConfig, _ ai.GenerationRequest) (ai.GenerationResult, error) {
	*p.keys = append(*p.keys, c.APIKey)
	return ai.GenerationResult{Text: *p.answer, InputTokens: 10, OutputTokens: 5}, *p.err
}
func (p fakeAIProvider) ListModels(context.Context, string) ([]ai.Model, error) {
	return []ai.Model{{ID: "gpt-6-luna"}, {ID: "tts-1"}, {ID: "gpt-image-configured"}}, nil
}

type aiAdmin struct {
	h      *Handler
	store  *fakeAIStore
	answer string
	fail   error
	keys   []string
}

// newAIAdmin has OpenAI active with a saved key and no check receipt.
func newAIAdmin(t *testing.T) *aiAdmin {
	a := &aiAdmin{answer: `{"answer":"ready"}`, store: &fakeAIStore{values: map[string]string{
		"ai_provider": "openai", "openai_api_key": "stored-secret", "openai_model": "gpt-6.1-terra",
		"openai_reasoning_effort": "low", "ai_max_output_tokens": "5000",
	}}}
	a.h = &Handler{mgr: &tenants.Manager{}, aiStore: a.store}
	a.h.aiProvider = func(id string) (ai.Provider, error) {
		real, err := ai.GetProvider(id)
		if err != nil {
			return nil, err
		}
		return fakeAIProvider{Provider: real, answer: &a.answer, err: &a.fail, keys: &a.keys}, nil
	}
	return a
}

func (a *aiAdmin) do(t *testing.T, handler http.HandlerFunc, method string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(method, "/", bytes.NewReader(raw)))
	for _, secret := range []string{"stored-secret", "typed-secret"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("response leaked a key: %s", w.Body.String())
		}
	}
	return w
}

func (a *aiAdmin) check(t *testing.T, req clientapi.AdminAICheckRequest) clientapi.AdminAICheckResponse {
	t.Helper()
	w := a.do(t, a.h.adminAICheck, http.MethodPost, req)
	var out clientapi.AdminAICheckResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	return out
}

// save returns the status and the machine-readable code.
func (a *aiAdmin) save(t *testing.T, req adminAISettingsRequest) (int, string) {
	t.Helper()
	w := a.do(t, a.h.adminAISettings, http.MethodPost, req)
	var out struct{ Code string }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out.Code
}

func activeSave() adminAISettingsRequest {
	return adminAISettingsRequest{Provider: "openai", Model: "gpt-6.1-terra", ReasoningEffort: "low", MaxOutputTokens: 5000}
}

func TestAdminAISaveWithoutReceipt(t *testing.T) {
	a := newAIAdmin(t)
	// The active configuration and its token limit need no check.
	req := activeSave()
	req.MaxOutputTokens = 6000
	req.APIKey = "stored-secret"
	if status, _ := a.save(t, req); status != http.StatusOK || a.store.values["ai_max_output_tokens"] != "6000" {
		t.Fatalf("unchanged save: %d", status)
	}
	for name, change := range map[string]func(*adminAISettingsRequest){
		"model":  func(r *adminAISettingsRequest) { r.Model = "gpt-6.2-sol" },
		"effort": func(r *adminAISettingsRequest) { r.ReasoningEffort = "high" },
		"key":    func(r *adminAISettingsRequest) { r.APIKey = "typed-secret" },
	} {
		req := activeSave()
		change(&req)
		if status, code := a.save(t, req); status != http.StatusConflict || code != aiCheckRequiredCode {
			t.Errorf("%s: %d %s", name, status, code)
		}
	}
	if a.store.values["openai_model"] != "gpt-6.1-terra" || a.store.values["openai_api_key"] != "stored-secret" {
		t.Fatal("a refused save wrote settings")
	}
	req = activeSave()
	req.ClearAPIKey = true
	if status, _ := a.save(t, req); status != http.StatusOK || a.store.values["openai_api_key"] != "" {
		t.Fatalf("clearing: %d", status)
	}
	if len(a.keys) != 0 {
		t.Fatal("saving called the provider")
	}
}

func TestAdminAIReceiptMatchesOnlyTheCheckedChoice(t *testing.T) {
	a := newAIAdmin(t)
	checked := clientapi.AdminAICheckRequest{Provider: "openai", Model: "gpt-6.2-sol", ReasoningEffort: "medium", APIKey: "typed-secret"}
	if got := a.check(t, checked); !got.OK || got.Reason != ai.CheckOK || got.CostUSD == nil || got.InputTokens != 10 {
		t.Fatalf("check: %+v", got)
	}
	if a.store.values["openai_api_key"] != "stored-secret" {
		t.Fatal("a check saved the typed key")
	}
	receipt := a.store.values[aiModelCheckKey]
	if strings.Contains(receipt, "secret") || !strings.Contains(receipt, "key_fingerprint") {
		t.Fatalf("receipt: %s", receipt)
	}
	good := adminAISettingsRequest{Provider: "openai", Model: "gpt-6.2-sol", ReasoningEffort: "medium", APIKey: "typed-secret", MaxOutputTokens: 5000}
	for name, change := range map[string]func(*adminAISettingsRequest){
		"model":      func(r *adminAISettingsRequest) { r.Model = "gpt-6-luna" },
		"effort":     func(r *adminAISettingsRequest) { r.ReasoningEffort = "high" },
		"stored key": func(r *adminAISettingsRequest) { r.APIKey = "" },
		"other key":  func(r *adminAISettingsRequest) { r.APIKey = "another" },
	} {
		req := good
		change(&req)
		if status, code := a.save(t, req); status != http.StatusConflict || code != aiCheckRequiredCode {
			t.Errorf("%s: %d %s", name, status, code)
		}
	}
	if status, _ := a.save(t, good); status != http.StatusOK || a.store.values["openai_model"] != "gpt-6.2-sol" {
		t.Fatalf("checked save: %d", status)
	}
	if got := a.keys; !slices.Equal(got, []string{"typed-secret"}) {
		t.Fatalf("keys used: %v", got)
	}
	// Without a typed key the stored one is checked.
	a.check(t, clientapi.AdminAICheckRequest{Provider: "openai", Model: "gpt-6-luna"})
	if a.keys[len(a.keys)-1] != "typed-secret" {
		t.Fatalf("keys used: %v", a.keys)
	}
}

func TestAdminAIProviderChangeNeedsCheckAndConfirmation(t *testing.T) {
	a := newAIAdmin(t)
	req := adminAISettingsRequest{Provider: "xai", Model: "grok-test", APIKey: "typed-secret", ReasoningEffort: "default", MaxOutputTokens: 5000, ConfirmProviderChange: true}
	if status, code := a.save(t, req); status != http.StatusConflict || code != aiCheckRequiredCode {
		t.Fatalf("unchecked: %d %s", status, code)
	}
	a.check(t, clientapi.AdminAICheckRequest{Provider: "xai", Model: "grok-test", APIKey: "typed-secret"})
	req.ConfirmProviderChange = false
	if status, code := a.save(t, req); status != http.StatusConflict || code != aiProviderConfirmationCode {
		t.Fatalf("unconfirmed: %d %s", status, code)
	}
	req.ConfirmProviderChange = true
	if status, _ := a.save(t, req); status != http.StatusOK || a.store.values["ai_provider"] != "xai" {
		t.Fatalf("confirmed: %d", status)
	}
	// Clearing a key may not be used to switch company silently.
	if status, code := a.save(t, adminAISettingsRequest{Provider: "openai", Model: "gpt-6-luna", ClearAPIKey: true, MaxOutputTokens: 5000, ConfirmProviderChange: true}); status != http.StatusConflict || code != aiCheckRequiredCode {
		t.Fatalf("clear and switch: %d %s", status, code)
	}
}

func TestAdminAICheckFailures(t *testing.T) {
	a := newAIAdmin(t)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, tc := range []struct {
		req  clientapi.AdminAICheckRequest
		want string
	}{
		{clientapi.AdminAICheckRequest{Provider: "xai", Model: "grok-test"}, ai.CheckNoKey},
		{clientapi.AdminAICheckRequest{Provider: "openai", Model: "bad id"}, ai.CheckInvalidModel},
		{clientapi.AdminAICheckRequest{Provider: "openai", Model: "gpt-6-luna"}, ai.CheckBadAnswer},
	} {
		a.answer = "raw model text"
		w := a.do(t, a.h.adminAICheck, http.MethodPost, tc.req)
		if !strings.Contains(w.Body.String(), `"reason":"`+tc.want+`"`) || strings.Contains(w.Body.String(), "raw model") {
			t.Errorf("%s: %s", tc.want, w.Body.String())
		}
	}
	if _, ok := a.store.values[aiModelCheckKey]; ok {
		t.Fatal("a failed check left a receipt")
	}
	a.check(t, clientapi.AdminAICheckRequest{Provider: "openai", Model: "gpt-6-luna", APIKey: "typed-secret"})
	if strings.Contains(logged.String(), "secret") || strings.Contains(logged.String(), "raw model") {
		t.Fatalf("log leaked: %s", logged.String())
	}
	for _, req := range []clientapi.AdminAICheckRequest{{Provider: "missing"}, {Provider: "openai", Model: "gpt-6-luna", ReasoningEffort: "nonsense"}} {
		if w := a.do(t, a.h.adminAICheck, http.MethodPost, req); w.Code != http.StatusBadRequest {
			t.Errorf("%+v: %d", req, w.Code)
		}
	}
	a.store.err = errors.New("registry down")
	if w := a.do(t, a.h.adminAICheck, http.MethodPost, clientapi.AdminAICheckRequest{Provider: "openai", Model: "gpt-6-luna"}); w.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable settings: %d", w.Code)
	}
	if status, _ := a.save(t, activeSave()); status != http.StatusInternalServerError {
		t.Fatalf("save with unreadable settings: %d", status)
	}
}

func (a *aiAdmin) settings(t *testing.T) clientapi.AdminAISettingsResponse {
	t.Helper()
	w := a.do(t, a.h.adminAISettings, http.MethodGet, nil)
	var out clientapi.AdminAISettingsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	return out
}

func TestAdminAISettingsReportsCheckedCardModelAndOverrides(t *testing.T) {
	a := newAIAdmin(t)
	own := map[string]map[string]string{
		"pinned":    {"ai_provider": "gemini", "gemini_api_key": "stored-secret", "openai_model": "ignored"},
		"model":     {"openai_model": "private-model-name", "openai_reasoning_effort": "high", "gemini_model": "irrelevant"},
		"inherited": {"gemini_api_key": "stored-secret"},
	}
	a.h.aiProfiles = func(context.Context) ([]aiProfile, error) {
		var out []aiProfile
		for _, name := range []string{"pinned", "model", "inherited", "offline"} {
			out = append(out, aiProfile{name: name, setting: func(_ context.Context, key string) (string, error) {
				if name == "offline" {
					return "", errors.New("tenant DB unreachable")
				}
				return own[name][key], nil
			}})
		}
		return out, nil
	}
	got := a.settings(t)
	want := []clientapi.AIProfileOverride{
		{Profile: "pinned", Settings: []string{"provider", "api_key"}},
		{Profile: "model", Settings: []string{"model", "reasoning_effort"}},
		{Profile: "offline", Unavailable: true},
	}
	if raw, expected := mustJSON(t, got.ProfileOverrides), mustJSON(t, want); raw != expected {
		t.Fatalf("overrides %s", raw)
	}
	// OpenAI's card is worded by the letter model, not the configured one.
	wantProvider, wantModel, wantEffort, err := storage.CardModel(storage.AIConfig{Provider: "openai", Providers: map[string]storage.AIProviderSettings{
		"openai": {APIKey: "k", Model: "gpt-6.1-terra", ReasoningEffort: "low"},
	}})
	if err != nil || got.CardModel == nil || *got.CardModel != (clientapi.AICardModel{Provider: wantProvider, Model: wantModel, ReasoningEffort: wantEffort}) || wantModel == "gpt-6.1-terra" {
		t.Fatalf("card model %+v, %v", got.CardModel, err)
	}
	isChecked := func() bool {
		for _, p := range a.settings(t).Providers {
			if p.ID == "openai" {
				return p.Checked
			}
		}
		return false
	}
	if isChecked() {
		t.Fatal("checked without a receipt")
	}
	a.check(t, clientapi.AdminAICheckRequest{Provider: "openai", Model: "gpt-6.1-terra", ReasoningEffort: "low"})
	if !isChecked() {
		t.Fatal("receipt not reported")
	}
	a.store.values["openai_api_key"] = "typed-secret"
	if isChecked() {
		t.Fatal("receipt survived a key change")
	}
	a.h.aiProfiles = func(context.Context) ([]aiProfile, error) { return nil, errors.New("registry down") }
	if !a.settings(t).ProfileOverridesUnavailable {
		t.Fatal("unreadable profile list not reported")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAdminAIModelsKeepsConfiguredModel(t *testing.T) {
	a := newAIAdmin(t)
	a.store.values["openai_model"] = "gpt-image-configured"
	w := a.do(t, a.h.adminAIModels, http.MethodPost, clientapi.AIModelsRequest{Provider: "openai"})
	var out clientapi.AIModelsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(out.Models) != 2 || out.Models[1].ID != "gpt-image-configured" || !slices.Contains(out.Models[0].ReasoningOptions, "medium") {
		t.Fatalf("models %+v", out.Models)
	}
}

func sdkStatus(status int) error {
	err := sdk.NewError("openai", "http", nil)
	err.StatusCode = status
	return err
}

type unusedAccessVerifier struct{}

func (unusedAccessVerifier) Verify(context.Context, string) (*accessauth.Identity, error) {
	return nil, errors.New("unused")
}

func TestAdminAICheckDeniesNonAdmin(t *testing.T) {
	a := newAIAdmin(t)
	a.h.accessVerifier = unusedAccessVerifier{}
	a.h.accessAPIKeyResolver = func(context.Context, string) (*storage.DB, string, bool, bool) {
		return &storage.DB{}, "health_member", false, true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/admin/ai-check", a.h.adminGuard(a.h.adminAICheck))
	r := httptest.NewRequest(http.MethodPost, "/api/admin/ai-check", strings.NewReader(`{"provider":"openai"}`))
	r.Header.Set("X-API-Key", "member")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || len(a.keys) != 0 {
		t.Fatalf("status %d", w.Code)
	}
}

// An unchanged save that read the settings before a confirmed switch must not
// write the old company back after it.
func TestAdminAISaveIsSerialised(t *testing.T) {
	a := newAIAdmin(t)
	a.check(t, clientapi.AdminAICheckRequest{Provider: "xai", Model: "grok-test", APIKey: "typed-secret"})
	loaded, switched := make(chan struct{}), make(chan struct{})
	a.store.afterLoad = func() {
		close(loaded)
		select {
		case <-switched:
		case <-time.After(200 * time.Millisecond):
		}
	}
	post := func(req adminAISettingsRequest) {
		raw, _ := json.Marshal(req)
		a.h.adminAISettings(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)))
	}
	stale := make(chan struct{})
	go func() {
		defer close(stale)
		post(activeSave())
	}()
	<-loaded
	go func() {
		defer close(switched)
		post(adminAISettingsRequest{Provider: "xai", Model: "grok-test", APIKey: "typed-secret", ReasoningEffort: "default", MaxOutputTokens: 5000, ConfirmProviderChange: true})
	}()
	<-stale
	<-switched
	if got := a.store.values["ai_provider"]; got != "xai" {
		t.Fatalf("active provider %q: the stale save undid the switch", got)
	}
}

func TestAdminAIClearingKeyKeepsTheGate(t *testing.T) {
	for name, change := range map[string]func(*adminAISettingsRequest){
		"model":  func(r *adminAISettingsRequest) { r.Model = "gpt-6.2-sol" },
		"effort": func(r *adminAISettingsRequest) { r.ReasoningEffort = "high" },
		"switch": func(r *adminAISettingsRequest) {
			r.Provider, r.Model, r.ReasoningEffort, r.ConfirmProviderChange = "xai", "grok-test", "default", true
		},
	} {
		a := newAIAdmin(t)
		req := activeSave()
		req.ClearAPIKey = true
		change(&req)
		if status, code := a.save(t, req); status != http.StatusConflict || code != aiCheckRequiredCode {
			t.Errorf("%s: %d %s", name, status, code)
		}
		if a.store.values["openai_api_key"] != "stored-secret" || a.store.values["ai_provider"] != "openai" {
			t.Errorf("%s: a refused save wrote settings", name)
		}
	}
}

func TestAdminAIFailedCheckRevokesReceipt(t *testing.T) {
	choice := clientapi.AdminAICheckRequest{Provider: "openai", Model: "gpt-6.1-terra", ReasoningEffort: "low"}
	for _, tc := range []struct {
		name, answer string
		err          error
		other        string
		kept         bool
	}{
		{name: "bad answer", answer: "nonsense", kept: false},
		{name: "refused", err: ai.ErrRefused, kept: false},
		{name: "timeout", err: context.DeadlineExceeded, kept: true},
		{name: "unavailable", err: errors.New("down"), kept: true},
		{name: "rate limited", err: sdkStatus(429), kept: true},
		{name: "other model", answer: "nonsense", other: "gpt-6-luna", kept: true},
	} {
		a := newAIAdmin(t)
		a.check(t, choice)
		a.answer, a.fail = tc.answer, tc.err
		second := choice
		if tc.other != "" {
			second.Model = tc.other
		}
		if a.check(t, second).OK {
			t.Fatalf("%s: passed", tc.name)
		}
		_, kept := aiCheckReceipts(a.store.values[aiModelCheckKey])["openai"]
		if kept != tc.kept {
			t.Errorf("%s: receipt kept=%v, want %v", tc.name, kept, tc.kept)
		}
	}
}

func TestAdminAISettingsReportsFixedCardModels(t *testing.T) {
	a := newAIAdmin(t)
	for _, p := range a.settings(t).Providers {
		want := ""
		if p.ID == "openai" {
			_, want, _, _ = storage.CardModel(storage.AIConfig{Provider: "openai", Providers: map[string]storage.AIProviderSettings{"openai": {APIKey: "k", Model: "any"}}})
		}
		if p.CardModel != want {
			t.Errorf("%s: fixed card model %q, want %q", p.ID, p.CardModel, want)
		}
	}
}
