package api

import (
	"health-receiver/internal/ai"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
)

type EnergyBackfillStatus struct {
	Running    bool                           `json:"running"`
	Done       bool                           `json:"done"`
	Progress   storage.EnergyBackfillProgress `json:"progress"`
	ElapsedSec int                            `json:"elapsed_sec"`
	StartedAt  string                         `json:"started_at,omitempty"`
	Err        string                         `json:"error,omitempty"`
}

type EnergyBackfillSummary struct {
	CompleteDailyScores int    `json:"complete_daily_scores"`
	BackfilledSnapshots int    `json:"backfilled_snapshots"`
	EarliestComplete    string `json:"earliest_complete,omitempty"`
	YesterdayInTZ       string `json:"yesterday_in_tz,omitempty"`
	TZ                  string `json:"tz,omitempty"`
}

type AdminAISettingsRequest struct {
	Provider        string `json:"provider"`
	APIKey          string `json:"api_key,omitempty"`
	ClearAPIKey     bool   `json:"clear_api_key,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	MaxOutputTokens int    `json:"max_output_tokens"`
	// Required when provider differs from the active one.
	ConfirmProviderChange bool `json:"confirm_provider_change,omitempty"`
}

type AdminAICheckRequest struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	APIKey          string `json:"api_key,omitempty"`
}

type AdminAICheckResponse struct {
	OK bool `json:"ok"`
	// One of ok, no_key, invalid_model, unauthorized, not_found, rate_limited,
	// refused, truncated, schema, unavailable, timeout, bad_answer.
	Reason       string   `json:"reason"`
	LatencyMS    int64    `json:"latency_ms"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
}

type AICardModel struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort"`
}

// AIProfileOverride names a profile's own AI settings, never their values.
type AIProfileOverride struct {
	Profile string `json:"profile"`
	// provider, model, api_key, reasoning_effort
	Settings    []string `json:"settings,omitempty"`
	Unavailable bool     `json:"unavailable,omitempty"`
}

type TodayInsightsB1QualityGateRequest struct {
	Corpus     ai.DailyInsightNarrativeCorpus           `json:"corpus"`
	Evaluation ai.DailyInsightNarrativeEvaluationOutput `json:"evaluation"`
}

type StatusMessage struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

type DateBoundsRequest struct {
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

type CacheBackfillResponse struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Schema  string `json:"schema"`
}

type MetricGapsResponse struct {
	Gaps []storage.DataGap `json:"gaps"`
}

type QualityAuditResponse struct {
	Entries []storage.QualityAuditEntry `json:"entries"`
	Weekly  storage.WeeklyQualityStats  `json:"weekly"`
}

type QualityFixResponse struct {
	ImpossibleFlagged int            `json:"impossible_flagged"`
	SuspectFlagged    int            `json:"suspect_flagged"`
	PerMetric         map[string]int `json:"per_metric"`
}

type CoverageUpdateRequest struct {
	EnabledSince string `json:"enabled_since,omitempty"`
}

type AIModelsRequest struct {
	Provider string `json:"provider"`
	APIKey   string `json:"api_key,omitempty"`
}

type AIModelsResponse struct {
	Models []AIModelInfo `json:"models"`
}

type AIModelInfo struct {
	ID               string   `json:"id"`
	DisplayName      string   `json:"display_name"`
	ReasoningOptions []string `json:"reasoning_options,omitempty"`
}

type AIProviderSettings struct {
	ID                string   `json:"id"`
	DisplayName       string   `json:"display_name"`
	DefaultModel      string   `json:"default_model"`
	SupportsReasoning bool     `json:"supports_reasoning"`
	ReasoningEfforts  []string `json:"reasoning_efforts"`
	Placeholder       string   `json:"api_key_placeholder"`
	Configured        bool     `json:"configured"`
	Model             string   `json:"model"`
	ReasoningEffort   string   `json:"reasoning_effort"`
	// The saved key, model and effort passed a check.
	Checked          bool     `json:"checked,omitempty"`
	ReasoningOptions []string `json:"reasoning_options,omitempty"`
	// Set when the main card is worded by this model whatever is chosen here.
	CardModel string `json:"card_model,omitempty"`
}

type AdminAISettingsResponse struct {
	Provider        string               `json:"provider"`
	MaxOutputTokens int                  `json:"max_output_tokens"`
	Enabled         bool                 `json:"enabled"`
	Providers       []AIProviderSettings `json:"providers"`
	// The model that words the main card for profiles without overrides.
	CardModel        *AICardModel        `json:"card_model,omitempty"`
	ProfileOverrides []AIProfileOverride `json:"profile_overrides,omitempty"`
	// Set when the list of profiles could not be read at all.
	ProfileOverridesUnavailable bool `json:"profile_overrides_unavailable,omitempty"`
}

type AdminEnergySettingsResponse struct {
	Beta               float64 `json:"energy.beta"`
	ZThreshold         float64 `json:"energy.z_threshold"`
	StressDrainEnabled bool    `json:"energy.stress_drain_enabled"`
	EffectiveBeta      float64 `json:"effective_beta"`
	Schema             string  `json:"schema"`
}

type TodayInsightsSettings struct {
	Schema    string `json:"schema"`
	B0Enabled bool   `json:"b0_enabled"`
	B1Enabled bool   `json:"b1_enabled"`
	Preview   bool   `json:"b1_preview_enabled"`
	Mode      string `json:"b1_narrative_mode"`
	Approved  bool   `json:"b1_quality_gate_approved"`
	Matches   bool   `json:"b1_quality_gate_matches_active_ai"`
}

type QualityGateResponse struct {
	Schema   string                                     `json:"schema"`
	Approval storage.TodayInsightsB1QualityGateApproval `json:"approval"`
	Gate     ai.DailyInsightNarrativeQualityGate        `json:"quality_gate"`
}

type AdminUser struct {
	Username            string                     `json:"username"`
	SchemaName          string                     `json:"schema_name"`
	APIKey              string                     `json:"api_key_masked"`
	Email               string                     `json:"email,omitempty"`
	IsAdmin             bool                       `json:"is_admin"`
	ProvisioningState   registry.ProvisioningState `json:"provisioning_state"`
	TenantID            string                     `json:"tenant_id,omitempty"`
	DBRole              string                     `json:"db_role,omitempty"`
	DBCredentialVersion int                        `json:"db_credential_version,omitempty"`
}

type AdminUsersResponse struct {
	Users []AdminUser `json:"users"`
}

type AdminNewUserResponse struct {
	Status string        `json:"status"`
	User   registry.User `json:"user"`
}

type AdminUserKey struct {
	Username string `json:"username"`
	APIKey   string `json:"api_key"`
}

type AdminCreateUser struct {
	Username   string `json:"username"`
	Password   string `json:"password,omitempty"`
	Email      string `json:"email,omitempty"`
	SchemaName string `json:"SchemaName,omitempty"`
	IsAdmin    bool   `json:"IsAdmin,omitempty"`
}

type ChronicLoadSettings struct {
	Schema string                          `json:"schema"`
	Config storage.ChronicLoadConfigStatus `json:"chronic_load_config"`
}

type ReadinessBackfillResult struct {
	Written int    `json:"written"`
	Error   string `json:"error,omitempty"`
}

type ReadinessBackfillResponse struct {
	Schema string                             `json:"schema"`
	From   string                             `json:"from"`
	To     string                             `json:"to"`
	Days   int                                `json:"days"`
	Force  bool                               `json:"force"`
	Config storage.ChronicLoadConfigStatus    `json:"chronic_load_config"`
	Scores map[string]ReadinessBackfillResult `json:"sub_scores"`
	Health storage.RedesignStorageStatus      `json:"schema_health"`
}

type ChipRecompute struct {
	Tenant  string                                   `json:"tenant"`
	Results []storage.ChipCalibrationRecomputeResult `json:"results"`
}

type ChipCalibrationResponse struct {
	Tenants []string             `json:"tenants"`
	Rows    []ChipCalibrationRow `json:"rows"`
	Results []ChipRecompute      `json:"recompute_results,omitempty"`
}

type OperationalReport struct {
	From    string           `json:"from"`
	To      string           `json:"to"`
	Days    int              `json:"days"`
	Tenants []string         `json:"tenants"`
	Rows    []OperationalRow `json:"rows"`
}

type MonitoringReport struct {
	Tenants []string        `json:"tenants"`
	Rows    []MonitoringRow `json:"rows"`
}

type ChipCalibrationRow struct {
	Tenant string `json:"tenant"`
	storage.ChipCalibration
}

type OperationalRow struct {
	Tenant string `json:"tenant"`
	storage.OperationalContractRow
}

type MonitoringRow struct {
	Tenant string `json:"tenant"`
	*storage.ReadinessMonitoringSummary
}

type PersonFactRequest struct {
	Code string `json:"code" jsonschema:"enum=leg,enum=back,enum=arm,enum=cold"`
	Days *int   `json:"days,omitempty" jsonschema:"minimum=1,maximum=90"`
}

type PersonFactsResponse struct {
	Facts   []storage.PersonFact       `json:"facts"`
	Options []storage.PersonFactOption `json:"options"`
}

type AuthMethodsResponse struct {
	Methods []string `json:"methods"`
}

type DeviceTokenRequest struct {
	Code     string `json:"code"`
	Verifier string `json:"verifier"`
}

type DeviceTokenResponse struct {
	APIKey   string `json:"api_key"`
	Username string `json:"username"`
	Scope    string `json:"scope" jsonschema:"enum=full,enum=read"`
	DeviceID string `json:"device_id,omitempty" jsonschema:"format=uuid"`
}

type DevicesResponse struct {
	Devices []registry.Device `json:"devices"`
}

func addDeviceOperations(paths map[string]any) {
	paths["/api/auth/methods"] = map[string]any{"get": map[string]any{
		"operationId": "getAuthMethods", "summary": "Available sign-in methods, browser first when enabled, otherwise manual only",
		"security": []any{}, "x-required-role": "public",
		"responses": map[string]any{"200": jsonResponseRef("AuthMethodsResponse")},
	}}
	paths["/api/auth/token"] = map[string]any{"post": map[string]any{
		"operationId": "exchangeDeviceCode", "summary": "Exchange a two-minute device code and S256 PKCE verifier once",
		"description": "Store api_key on receipt. Use device_id for push registration and removal with this key.",
		"security":    []any{}, "x-required-role": "public",
		"requestBody": jsonRequestBody("DeviceTokenRequest"),
		"responses":   map[string]any{"200": jsonResponseRef("DeviceTokenResponse"), "400": jsonErrorResponse("Invalid device exchange.")},
	}}
	list := getOperation("listDevices", "List connected devices with a browser session or shared key", nil, jsonResponseRef("DevicesResponse"))
	list["responses"].(map[string]any)["403"] = plainTextResponse("Device keys cannot manage devices.")
	paths["/api/devices"] = map[string]any{"get": list}
	revoke := func(id, summary string) map[string]any {
		return map[string]any{
			"operationId": id, "summary": summary,
			"responses": map[string]any{
				"204": map[string]any{"description": "Device access revoked or already absent."},
				"401": jsonErrorResponse("Authentication required."),
				"403": plainTextResponse("Credential cannot perform this operation."),
				"500": plainTextResponse("Device revocation failed."),
			},
		}
	}
	other := revoke("revokeDevice", "Revoke a device of this profile with a browser session or shared key")
	other["parameters"] = []any{map[string]any{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string", "format": "uuid"}}}
	other["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid device id.")
	paths["/api/devices/{id}"] = map[string]any{"delete": other}
	current := revoke("revokeCurrentDevice", "Revoke the calling device key, including a read-only key")
	current["security"] = []any{map[string]any{"ApiKeyAuth": []any{}}}
	paths["/api/devices/current"] = map[string]any{"delete": current}
}
