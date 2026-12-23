package ui

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"health-receiver/internal/ai"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/storage"
)

// aiModelCheckKey holds, per provider, the last successful model check.
const aiModelCheckKey = "ai_model_check"

const (
	aiCheckRequiredCode        = "ai_check_required"
	aiProviderConfirmationCode = "ai_provider_confirmation_required"

	aiProfileReadTimeout = 3 * time.Second
)

var errInvalidAIModel = errors.New("invalid model ID")

type globalSettingsStore interface {
	LoadAllGlobalSettings(ctx context.Context) (map[string]string, error)
	SaveGlobalSettings(ctx context.Context, kv map[string]string) error
}

// aiCheckReceipt proves that this key, model and effort answered a check.
type aiCheckReceipt struct {
	Model          string    `json:"model"`
	Effort         string    `json:"effort"`
	CheckedAt      time.Time `json:"checked_at"`
	KeyFingerprint string    `json:"key_fingerprint"`
}

// aiProfile reads one profile's own settings rows.
type aiProfile struct {
	name    string
	setting func(ctx context.Context, key string) (string, error)
}

// aiKeyFingerprint tells whether a receipt was made with a given key without
// revealing it. It is an HMAC keyed by the API key itself over the provider ID:
// provider keys are long random strings, so the digest cannot be searched back
// to the key, no server secret has to be kept, and the same key typed for
// another provider gives another value. 128 bits are plenty to tell keys apart.
func aiKeyFingerprint(provider, key string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("health-ai-model-check\x00" + provider))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func aiCheckReceipts(raw string) map[string]aiCheckReceipt {
	out := map[string]aiCheckReceipt{}
	if json.Unmarshal([]byte(raw), &out) != nil || out == nil {
		return map[string]aiCheckReceipt{}
	}
	return out
}

func (r aiCheckReceipt) matches(provider, model, effort, key string) bool {
	return key != "" && r.Model == model && r.Effort == effort &&
		hmac.Equal([]byte(r.KeyFingerprint), []byte(aiKeyFingerprint(provider, key)))
}

// normalizeAIModel and normalizeAIEffort are shared by check and save, so that
// a receipt and the settings it authorises spell a choice the same way.
func normalizeAIModel(descriptor ai.ProviderDescriptor, model string) (string, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		model = descriptor.DefaultModel
	}
	if model == "" {
		return "", fmt.Errorf("model is required")
	}
	if !ai.ValidModelID(descriptor.ID, model) {
		return "", errInvalidAIModel
	}
	if descriptor.ID == ai.ProviderAnthropic && !ai.ValidClaudeModel(model) {
		return "", fmt.Errorf("invalid Claude model: %w", errInvalidAIModel)
	}
	return model, nil
}

func normalizeAIEffort(descriptor ai.ProviderDescriptor, model, effort string) (string, error) {
	if !descriptor.SupportsReasoning {
		return "", nil
	}
	effort = strings.TrimSpace(effort)
	if effort == "" {
		effort = descriptor.DefaultReasoning
	}
	if !ai.ValidReasoningEffortForProviderModel(descriptor.ID, model, effort) {
		return "", fmt.Errorf("invalid reasoning_effort")
	}
	return effort, nil
}

// savedAIChoice is the model and effort the settings response shows.
func savedAIChoice(cfg storage.AIConfig, provider string) (model, effort string) {
	settings := cfg.SettingsFor(provider)
	model, effort = settings.Model, settings.ReasoningEffort
	if p, err := ai.GetProvider(provider); err == nil {
		if model == "" {
			model = p.Descriptor().DefaultModel
		}
		if effort == "" {
			effort = p.Descriptor().DefaultReasoning
		}
	}
	return model, effort
}

// gateAIChange refuses to activate an unchecked choice, or to send every
// profile's data to another company without a confirmation. Saves that leave the active
// provider, model, effort and key alone always pass, as does clearing the key
// while provider, model and effort stay. It returns an empty code to let the
// save through.
func gateAIChange(current storage.AIConfig, clean map[string]string, body adminAISettingsRequest, receipts string) (code, message string) {
	provider := clean["ai_provider"]
	model, effort := clean[provider+"_model"], clean[provider+"_reasoning_effort"]
	storedKey := current.SettingsFor(provider).APIKey
	key := storedKey
	if typed, ok := clean[provider+"_api_key"]; ok {
		key = typed
	}
	savedModel, savedEffort := savedAIChoice(current, provider)
	switching := provider != current.Provider
	choiceChanged := switching || model != savedModel || effort != savedEffort
	changed := choiceChanged || key != storedKey
	// Without a key nothing is sent; a new choice still has to be checked.
	clearingOnly := body.ClearAPIKey && !choiceChanged
	if changed && !clearingOnly && !aiCheckReceipts(receipts)[provider].matches(provider, model, effort, key) {
		return aiCheckRequiredCode, "Check this provider, model, reasoning level and key before making it active."
	}
	if switching && !body.ConfirmProviderChange {
		return aiProviderConfirmationCode, "Confirm the change of company: the data of all profiles without their own provider will be sent to the new one."
	}
	return "", ""
}

func writeAIConflict(w http.ResponseWriter, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message, "code": code})
}

func (h *Handler) globalSettings() globalSettingsStore {
	if h.aiStore != nil {
		return h.aiStore
	}
	if h.reg == nil {
		return nil
	}
	return h.reg
}

// saveAISettings gates and writes one change under the settings mutex, so that
// no other save can move the active choice between the two. It answers the
// request itself and returns false when nothing was written.
func (h *Handler) saveAISettings(w http.ResponseWriter, r *http.Request, schema string, store globalSettingsStore,
	clean map[string]string, body adminAISettingsRequest) bool {
	h.aiSettingsMu.Lock()
	defer h.aiSettingsMu.Unlock()
	current, globals, err := h.loadAIDefaults(r.Context(), schema)
	if err != nil {
		log.Printf("adminAISettings: %v", err)
		http.Error(w, "settings unavailable", http.StatusInternalServerError)
		return false
	}
	if code, message := gateAIChange(current, clean, body, globals[aiModelCheckKey]); code != "" {
		writeAIConflict(w, code, message)
		return false
	}
	if err := store.SaveGlobalSettings(r.Context(), clean); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return false
	}
	return true
}

// loadAIDefaults reads global settings strictly: a failed read must not look
// like an installation without a key or an active provider.
func (h *Handler) loadAIDefaults(ctx context.Context, schema string) (storage.AIConfig, map[string]string, error) {
	var globals map[string]string
	if store := h.globalSettings(); store != nil {
		var err error
		if globals, err = store.LoadAllGlobalSettings(ctx); err != nil {
			return storage.AIConfig{}, nil, fmt.Errorf("load global settings: %w", err)
		}
	}
	cfg := h.mgr.AIDefaultsWith(schema, globals)
	if cfg.Provider == "" {
		cfg.Provider = ai.ProviderGemini
	}
	return cfg, globals, nil
}

func (h *Handler) providerFor(id string) (ai.Provider, error) {
	if h.aiProvider != nil {
		return h.aiProvider(id)
	}
	return ai.GetProvider(id)
}

// adminAICheck handles POST /api/admin/ai-check. It logs and returns neither
// the key nor anything the provider wrote.
func (h *Handler) adminAICheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body clientapi.AdminAICheckRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	body.Provider = strings.TrimSpace(body.Provider)
	provider, err := h.providerFor(body.Provider)
	if err != nil {
		http.Error(w, "unknown AI provider", http.StatusBadRequest)
		return
	}
	answer := func(result ai.CheckResult) {
		jsonResponse(w, clientapi.AdminAICheckResponse{
			OK: result.Reason == ai.CheckOK, Reason: result.Reason,
			LatencyMS:   result.Latency.Milliseconds(),
			InputTokens: result.InputTokens, OutputTokens: result.OutputTokens, CostUSD: result.CostUSD,
		})
	}
	descriptor := provider.Descriptor()
	model, err := normalizeAIModel(descriptor, body.Model)
	if err != nil {
		answer(ai.CheckResult{Reason: ai.CheckInvalidModel})
		return
	}
	effort, err := normalizeAIEffort(descriptor, model, body.ReasoningEffort)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	current, _, err := h.loadAIDefaults(r.Context(), h.tenantSchema(r))
	if err != nil {
		log.Printf("adminAICheck: %v", err)
		http.Error(w, "settings unavailable", http.StatusInternalServerError)
		return
	}
	key := strings.TrimSpace(body.APIKey)
	if key == "" {
		key = current.SettingsFor(descriptor.ID).APIKey
	}
	if key == "" {
		answer(ai.CheckResult{Reason: ai.CheckNoKey})
		return
	}
	// The provider call runs outside the mutex: it may take a minute.
	result := ai.CheckModel(r.Context(), provider, ai.ProviderConfig{APIKey: key, Model: model, ReasoningEffort: effort})
	log.Printf("adminAICheck: provider=%s reason=%s latency=%s", descriptor.ID, result.Reason, result.Latency.Round(time.Millisecond))
	if err := h.recordAICheck(r.Context(), descriptor.ID, model, effort, key, result.Reason); err != nil {
		log.Printf("adminAICheck: save receipt: %v", err)
		http.Error(w, "could not save the check result", http.StatusInternalServerError)
		return
	}
	answer(result)
}

// recordAICheck keeps the receipts true to the latest answer: a success stores
// one, and a failure removes the receipt of the same model, effort and key. A
// timeout, a rate limit or an unavailable provider says nothing about the
// choice, so the receipt stays. The Admin UI follows the same rule.
func (h *Handler) recordAICheck(ctx context.Context, provider, model, effort, key, reason string) error {
	switch reason {
	case ai.CheckTimeout, ai.CheckRateLimited, ai.CheckUnavailable:
		return nil
	}
	store := h.globalSettings()
	if store == nil {
		return errors.New("registry unavailable")
	}
	h.aiSettingsMu.Lock()
	defer h.aiSettingsMu.Unlock()
	globals, err := store.LoadAllGlobalSettings(ctx)
	if err != nil {
		return err
	}
	receipts := aiCheckReceipts(globals[aiModelCheckKey])
	switch {
	case reason == ai.CheckOK:
		receipts[provider] = aiCheckReceipt{Model: model, Effort: effort, CheckedAt: time.Now().UTC(), KeyFingerprint: aiKeyFingerprint(provider, key)}
	case receipts[provider].matches(provider, model, effort, key):
		delete(receipts, provider)
	default:
		return nil
	}
	raw, err := json.Marshal(receipts)
	if err != nil {
		return err
	}
	return store.SaveGlobalSettings(ctx, map[string]string{aiModelCheckKey: string(raw)})
}

func markChecked(out *clientapi.AdminAISettingsResponse, cfg storage.AIConfig, raw string) {
	receipts := aiCheckReceipts(raw)
	for i := range out.Providers {
		id := out.Providers[i].ID
		model, effort := savedAIChoice(cfg, id)
		out.Providers[i].Checked = receipts[id].matches(id, model, effort, cfg.SettingsFor(id).APIKey)
	}
}

func cardModel(cfg storage.AIConfig) *clientapi.AICardModel {
	if !cfg.Enabled() {
		return nil
	}
	provider, model, effort, err := storage.CardModel(cfg)
	if err != nil {
		return nil
	}
	return &clientapi.AICardModel{Provider: provider, Model: model, ReasoningEffort: effort}
}

// fixedCardModels tells, per provider, which model words the card whatever is
// chosen for that provider; other providers get no value. It asks CardModel
// with a model ID nobody has, so the rule is not repeated here.
func fixedCardModels(out *clientapi.AdminAISettingsResponse, cfg storage.AIConfig) {
	const probe = "card-probe"
	for i := range out.Providers {
		id := out.Providers[i].ID
		trial := cfg.Clone()
		trial.Provider = id
		trial.SetSettingsFor(id, storage.AIProviderSettings{APIKey: probe, Model: probe, ReasoningEffort: ai.ReasoningDefault})
		if _, model, _, err := storage.CardModel(trial); err == nil && model != probe {
			out.Providers[i].CardModel = model
		}
	}
}

// adminModelList drops obvious non-text models, but never the configured one,
// and attaches the reasoning levels of each model.
func adminModelList(provider, configured string, models []ai.Model) []clientapi.AIModelInfo {
	out := make([]clientapi.AIModelInfo, 0, len(models))
	for _, model := range models {
		if model.ID != configured && !ai.LooksLikeTextModel(model.ID) {
			continue
		}
		out = append(out, clientapi.AIModelInfo{ID: model.ID, DisplayName: model.DisplayName,
			ReasoningOptions: ai.ReasoningOptions(provider, model.ID)})
	}
	return out
}

func (h *Handler) registryAIProfiles(ctx context.Context) ([]aiProfile, error) {
	if h.reg == nil {
		return nil, nil
	}
	users, err := h.reg.ListActiveUsers(ctx)
	if err != nil {
		return nil, err
	}
	profiles := make([]aiProfile, 0, len(users))
	for _, user := range users {
		schema := user.SchemaName
		profiles = append(profiles, aiProfile{name: user.Username, setting: func(ctx context.Context, key string) (string, error) {
			db, err := h.mgr.GetOrCreate(ctx, schema)
			if err != nil {
				return "", err
			}
			return db.GetSettingStrictContext(ctx, key)
		}})
	}
	return profiles, nil
}

// profileAIOverrides lists the profiles whose own rows decide which provider,
// model, key or effort they use, instead of the installation settings.
func (h *Handler) profileAIOverrides(ctx context.Context, active string) ([]clientapi.AIProfileOverride, bool) {
	list := h.aiProfiles
	if list == nil {
		list = h.registryAIProfiles
	}
	profiles, err := list(ctx)
	if err != nil {
		log.Printf("profileAIOverrides: %v", err)
		return nil, true
	}
	var out []clientapi.AIProfileOverride
	for _, profile := range profiles {
		settings, err := ownAISettings(ctx, profile, active)
		switch {
		case err != nil:
			log.Printf("profileAIOverrides: profile %q: %v", profile.name, err)
			out = append(out, clientapi.AIProfileOverride{Profile: profile.name, Unavailable: true})
		case len(settings) > 0:
			out = append(out, clientapi.AIProfileOverride{Profile: profile.name, Settings: settings})
		}
	}
	return out, false
}

func ownAISettings(ctx context.Context, profile aiProfile, active string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, aiProfileReadTimeout)
	defer cancel()
	own, err := profile.setting(ctx, "ai_provider")
	if err != nil {
		return nil, err
	}
	var names []string
	effective := active
	if own != "" {
		names, effective = append(names, "provider"), own
	}
	for _, name := range []string{"model", "api_key", "reasoning_effort"} {
		value, err := profile.setting(ctx, effective+"_"+name)
		if err != nil {
			return nil, err
		}
		if value != "" {
			names = append(names, name)
		}
	}
	return names, nil
}
