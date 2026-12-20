package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/metriccontract"
	"health-receiver/internal/storage"

	"github.com/google/uuid"
	"github.com/invopop/jsonschema"
)

const (
	OpenAPIVersion  = "3.1.0"
	ContractVersion = "0.5.0"
)

// GenerateOpenAPI builds the canonical public client contract. Route metadata
// is explicit; response schemas are reflected from the exact Go values encoded
// by handlers. This keeps the contract deterministic without making handler
// registration depend on documentation code.
func GenerateOpenAPI() ([]byte, error) {
	schemas := map[string]any{}
	values := map[string]any{
		"AuthMethodsResponse":             AuthMethodsResponse{},
		"DeviceTokenRequest":              DeviceTokenRequest{},
		"DeviceTokenResponse":             DeviceTokenResponse{},
		"DevicesResponse":                 DevicesResponse{},
		"AIBriefingResponse":              AIBriefingResponse{},
		"DashboardResponse":               storage.DashboardResponse{},
		"DerivedMetricsResponse":          DerivedMetricsResponse{},
		"EnergyHistoryDayResponse":        EnergyHistoryDayResponse{},
		"ExplanationView":                 explain.ExplanationView{},
		"EnergyHistoryHourResponse":       EnergyHistoryHourResponse{},
		"HealthBriefingResponse":          health.BriefingResponse{},
		"MetricCatalogResponse":           []MetricCatalogItem{},
		"LatestMetricsResponse":           []storage.LatestValue{},
		"SectionsResponse":                SectionsResponse{},
		"MetricQuantityResponse":          MetricQuantityResponse{},
		"MetricDataResponse":              MetricDataResponse{},
		"CatalogSeriesResponse":           CatalogSeriesResponse{},
		"MetricRangeResponse":             MetricRangeResponse{},
		"ReadinessHistoryResponse":        ReadinessHistoryResponse{},
		"ReportHistoryResponse":           ReportHistoryResponse{},
		"ReportHistoryDetail":             storage.ReportHistoryDetail{},
		"ReportHistoryItem":               storage.ReportHistoryItem{},
		"InboxFeedResponse":               InboxFeedResponse{},
		"InboxDetailResponse":             InboxDetailResponse{},
		"InboxPendingResponse":            InboxPendingResponse{},
		"InboxReadResponse":               InboxReadResponse{},
		"InboxReadAllRequest":             InboxReadAllRequest{},
		"InboxReadAllResponse":            InboxReadAllResponse{},
		"NotificationPreferencesResponse": NotificationPreferencesResponse{},
		"NotificationPreferencesRequest":  NotificationPreferencesRequest{},
		"PromptAnswerRequest":             PromptAnswerRequest{},
		"PromptAnswerResponse":            PromptAnswerResponse{},
		"PromptExpiredResponse":           PromptExpiredResponse{},
		"PushDeviceRegisterRequest":       PushDeviceRegisterRequest{},
		"PushDeviceRegisterResponse":      PushDeviceRegisterResponse{},
		"SectionResponse":                 SectionResponse{},
		"ScreenView":                      ScreenView{},
		"SessionResponse":                 SessionResponse{},
		"PersonFactsResponse":             PersonFactsResponse{},
		"PersonFactRequest":               PersonFactRequest{},
		"NotificationSettingsResponse":    NotificationSettingsResponse{},
		"NotificationSettingsRequest":     NotificationSettingsRequest{},
		"SettingsUpdateResponse":          SettingsUpdateResponse{},
		"SleepDurationBalanceResponse":    SleepDurationBalanceResponse{},
		"SleepNightsResponse":             SleepNightsResponse{},
		"SleepDurationComparisonResponse": SleepDurationComparisonResponse{},
		"SleepGoalRequest":                SleepGoalRequest{},
		"SleepGoalResponse":               SleepGoalResponse{},
		"TodayInsightsResponse":           TodayInsightsResponse{},
		"MonitorSeriesResponse":           MonitorSeriesResponse{},
	}
	maintenance := maintenanceSchemas()
	for name, value := range maintenance {
		values[name] = value
	}
	for name, value := range values {
		schema, err := reflectedSchema(value)
		if err != nil {
			return nil, fmt.Errorf("schema %s: %w", name, err)
		}
		if _, ok := maintenance[name]; ok {
			describeNullablePointers(schema, reflect.TypeOf(value))
		}
		schemas[name] = schema
	}
	for name, schema := range schemas {
		// Screen arrays are never null: an empty blocks or points array has
		// its own meaning (no data yet, empty period).
		if name == "ScreenView" {
			continue
		}
		allowNullableArrays(schema)
	}

	todayProps := schemas["TodayInsightsResponse"].(map[string]any)["properties"].(map[string]any)
	todayProps["briefing"] = schemaRef("HealthBriefingResponse")
	todayProps["screen"] = schemaRef("ScreenView")

	// These are stable wire enums already defined by server business logic.
	// Reflection cannot infer enum values from plain Go strings.
	for _, enum := range []struct {
		schema string
		path   []string
		values []string
	}{
		{"HealthBriefingResponse", []string{"overall"}, []string{"", "good", "fair", "low"}},
		{"HealthBriefingResponse", []string{"readiness_band"}, []string{"", "optimal", "fair", "low"}},
		{"HealthBriefingResponse", []string{"readiness_today_band"}, []string{"", "optimal", "fair", "low"}},
		{"HealthBriefingResponse", []string{"energy_bank_status"}, []string{"stale"}},
		{"HealthBriefingResponse", []string{"readiness_provenance"}, []string{"go", "dbt"}},
		{"ReadinessHistoryResponse", []string{"provenance"}, []string{"go", "dbt"}},
		{"MetricQuantityResponse", []string{"provenance"}, []string{"go", "dbt"}},
		{"SleepDurationBalanceResponse", []string{"state"}, []string{"complete", "partial", "incomplete"}},
		{"SleepDurationBalanceResponse", []string{"goal_source"}, []string{"manual", "default", "mixed"}},
		{"SleepDurationBalanceResponse", []string{"confidence"}, []string{"normal", "low"}},
	} {
		if err := setPropertyEnum(schemas[enum.schema], enum.path, enum.values...); err != nil {
			return nil, fmt.Errorf("schema %s: %w", enum.schema, err)
		}
	}
	for _, enum := range []struct {
		schema string
		parent string
		child  string
		values []string
	}{
		{"HealthBriefingResponse", "sections", "status", []string{"good", "fair", "low"}},
		{"HealthBriefingResponse", "energy_bank", "action_verdict", []string{"push_hard", "moderate", "active_recovery", "rest", "insufficient_data"}},
		{"HealthBriefingResponse", "readiness_serving", "status", []string{"fresh", "missing", "stale", "data_accruing", "low_coverage", "capped"}},
		{"HealthBriefingResponse", "readiness_serving", "confidence", []string{"final", "provisional", "low"}},
		{"ReadinessHistoryResponse", "points", "band", []string{"optimal", "fair", "low"}},
		{"DerivedMetricsResponse", "values", "value_type", []string{"number", "text", "timestamp", "json"}},
		{"DerivedMetricsResponse", "values", "state", []string{"provisional", "final"}},
		{"EnergyHistoryDayResponse", "points", "verdict", []string{"push_hard", "moderate", "active_recovery", "rest", "insufficient_data"}},
	} {
		if err := setNestedPropertyEnum(schemas[enum.schema], enum.parent, enum.child, enum.values...); err != nil {
			return nil, fmt.Errorf("schema %s: %w", enum.schema, err)
		}
	}
	// These catalog and chart handlers initialize their collections on empty profiles.
	for _, name := range []string{"LatestMetricsResponse", "MetricCatalogResponse"} {
		schemas[name].(map[string]any)["type"] = "array"
	}
	for name, field := range map[string]string{
		"AuthMethodsResponse":    "methods",
		"DevicesResponse":        "devices",
		"MetricQuantityResponse": "points",
		"SectionsResponse":       "sections",
		"InboxFeedResponse":      "items",
		"InboxPendingResponse":   "prompts",
	} {
		schemas[name].(map[string]any)["properties"].(map[string]any)[field].(map[string]any)["type"] = "array"
	}
	configureMaintenanceInputs(schemas)
	allowPropertyNull(schemas["HealthBriefingResponse"], "sleep")
	// Pointer values are encoded as JSON null by the handler. Reflection keeps
	// the scalar element type but does not retain pointer nullability, so make
	// this wire behaviour explicit for generated clients.
	allowPropertyNull(schemas["SleepDurationBalanceResponse"], "balance_hours")
	allowPropertyNull(schemas["SleepGoalResponse"], "goal")

	doc := map[string]any{
		"openapi": OpenAPIVersion,
		"info": map[string]any{
			"title":       "Health Dashboard Client API",
			"version":     ContractVersion,
			"description": "Shared client API for Health web and iOS. Tenant identity and administrator privileges are resolved from the authenticated backend context.",
		},
		"servers": []any{map[string]any{"url": "/"}},
		"security": []any{
			map[string]any{"ApiKeyAuth": []any{}},
			map[string]any{"SessionCookie": []any{}},
		},
		"paths": clientPaths(),
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"ApiKeyAuth": map[string]any{
					"type":        "apiKey",
					"in":          "header",
					"name":        "X-API-Key",
					"description": "Per-tenant API key used by native and machine clients.",
				},
				"SessionCookie": map[string]any{
					"type":        "apiKey",
					"in":          "cookie",
					"name":        "auth",
					"description": "Opaque local browser session. Authentik ForwardAuth may establish this session, but clients must not synthesize trusted proxy headers.",
				},
			},
			"schemas": schemas,
		},
		"x-compatibility-policy": map[string]any{
			"default": "additive",
			"breaking": []any{
				"remove a documented path or operation",
				"remove or redirect a documented success response schema",
				"remove a parameter or narrow its accepted values",
				"remove a required response field",
				"change a response field type",
				"remove null from an optional response field",
				"narrow a documented enum",
			},
		},
		"x-tenant-resolution": "The backend resolves the requester from the authenticated API key or session. Scoped administrator operations can select a registry-validated target.",
	}

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal OpenAPI: %w", err)
	}
	return append(out, '\n'), nil
}

func clientPaths() map[string]any {
	energyOperation := getOperation(
		"getEnergyHistory",
		"EnergyBank day or intraday history",
		[]any{
			enumQueryParameter("granularity", "day", "day", "hour"),
			integerQueryParameter("days", 14, 1, 365),
			integerQueryParameter("hours", 72, 1, 720),
		},
		map[string]any{
			"description": "Energy history. The response schema is selected by granularity.",
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": map[string]any{
						"oneOf": []any{
							schemaRef("EnergyHistoryDayResponse"),
							schemaRef("EnergyHistoryHourResponse"),
						},
						"discriminator": map[string]any{
							"propertyName": "granularity",
							"mapping": map[string]any{
								"day":  "#/components/schemas/EnergyHistoryDayResponse",
								"hour": "#/components/schemas/EnergyHistoryHourResponse",
							},
						},
					},
				},
			},
		},
	)
	energyOperation["responses"].(map[string]any)["400"] = plainTextResponse(
		"Invalid granularity. Use day or hour.",
	)
	derivedMetricsOperation := getOperation(
		"getDerivedMetrics",
		"Canonical service-derived metric history",
		[]any{
			requiredEnumQueryParameter("metric", "Canonical metric name. Missing or unsupported values return 400.", "wake_time"),
			dateQueryParameter("from", "Start date in YYYY-MM-DD; defaults to 30 days before to."),
			dateQueryParameter("to", "End date in YYYY-MM-DD; defaults to tenant-local today."),
		},
		jsonResponseRef("DerivedMetricsResponse"),
	)
	derivedMetricsOperation["responses"].(map[string]any)["400"] = jsonErrorResponse(
		"Missing or unsupported metric, or an invalid date range.",
	)
	todayInsightsOperation := getOperation(
		"getTodayInsights",
		"Current-day factual insight snapshot and non-blocking narrative state",
		[]any{langParameter(), enumQueryParameter("include_today", "none", "none", "briefing", "catalog5")},
		jsonResponseRef("TodayInsightsResponse"),
	)
	todayInsightsOperation["responses"].(map[string]any)["400"] = plainTextResponse(
		"The endpoint is today-only and does not accept a date parameter.",
	)
	todayInsightsOperation["responses"].(map[string]any)["503"] = plainTextResponse(
		"Current-day source data is not available yet.",
	)
	monitorSeriesOperation := getOperation(
		"getMonitorSeries",
		"History of one Today monitor tile, on the monitor's own overnight or daily basis",
		[]any{
			requiredEnumQueryParameter("key", "Monitor tile key. Missing or unsupported values return 400.", "resting_hr", "hrv", "respiratory_rate", "wrist_temp", "spo2"),
			dateQueryParameter("from", "Start date in YYYY-MM-DD; defaults to 13 days before to."),
			dateQueryParameter("to", "End date in YYYY-MM-DD; defaults to tenant-local today."),
		},
		jsonResponseRef("MonitorSeriesResponse"),
	)
	monitorSeriesOperation["responses"].(map[string]any)["400"] = jsonErrorResponse(
		"Missing or unsupported key, or an invalid date range.",
	)
	monitorSeriesOperation["responses"].(map[string]any)["500"] = jsonErrorResponse(
		"The monitor series could not be read.",
	)
	inboxContractParam := map[string]any{
		"name":        "X-Health-Inbox-Contract",
		"in":          "header",
		"required":    false,
		"description": "Optional Inbox contract version. Omit or send 1 for v1 clients (morning_report + prompt_checkin only); send 2 for all communication scenarios, unread_count, and snapshot_at.",
		"schema":      map[string]any{"type": "string", "enum": []any{"1", "2"}},
	}
	inboxListOperation := getOperation(
		"listInbox",
		"Chronological feed of Inbox reports, updates, digests, nudges, and interactive prompts",
		[]any{
			inboxContractParam,
			langParameter(),
			integerQueryParameter("limit", 20, 1, 100),
			plainStringQueryParameter("cursor", "Opaque continuation cursor ordered by (created_at, id)."),
			optionalEnumQuery("filter", "Optional read filter for contract v2 clients.", "all", "unread"),
			plainStringQueryParameter("kind", "Optional Inbox item kind filter for contract v2 clients."),
		},
		jsonResponseRef("InboxFeedResponse"),
	)
	inboxListOperation["responses"].(map[string]any)["404"] = plainTextResponse("In-app Inbox is disabled for this profile.")
	inboxPendingOperation := getOperation(
		"listPendingInboxPrompts",
		"Active unanswered interactive prompts for today (and unread_count in contract v2)",
		[]any{inboxContractParam, langParameter()},
		jsonResponseRef("InboxPendingResponse"),
	)
	inboxPendingOperation["responses"].(map[string]any)["404"] = plainTextResponse("In-app Inbox is disabled for this profile.")
	inboxItemOperation := getOperation(
		"getInboxItem",
		"Inbox item detail with normalized report text or canonical interactive prompt state",
		[]any{
			inboxContractParam,
			map[string]any{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string", "format": "uuid"}},
			langParameter(),
		},
		jsonResponseRef("InboxDetailResponse"),
	)
	inboxItemOperation["responses"].(map[string]any)["404"] = plainTextResponse("In-app Inbox is disabled for this profile, or the requested item was not found.")
	inboxMarkReadOperation := map[string]any{
		"operationId": "markInboxItemRead",
		"summary":     "Idempotently mark an Inbox item as read and return updated unread_count",
		"parameters": []any{
			inboxContractParam,
			map[string]any{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string", "format": "uuid"}},
		},
		"responses": map[string]any{
			"200": jsonResponseRef("InboxReadResponse"),
			"401": plainTextResponse("Authentication is required."),
			"404": plainTextResponse("In-app Inbox is disabled for this profile, or the requested item was not found."),
		},
	}
	inboxReadAllOperation := map[string]any{
		"operationId": "markAllInboxRead",
		"summary":     "Mark all unread Inbox items created at or before the snapshot watermark as read",
		"parameters":  []any{inboxContractParam},
		"requestBody": map[string]any{
			"required": false,
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": schemaRef("InboxReadAllRequest"),
				},
			},
		},
		"responses": map[string]any{
			"200": jsonResponseRef("InboxReadAllResponse"),
			"400": jsonErrorResponse("Invalid JSON body."),
			"401": plainTextResponse("Authentication is required."),
			"404": plainTextResponse("In-app Inbox is disabled for this profile."),
		},
	}
	notifPrefsGetOperation := getOperation(
		"getNotificationPreferences",
		"Per-profile notification schedule, APNs push category preferences (Telegram fields are deprecated and ignored)",
		[]any{langParameter()},
		jsonResponseRef("NotificationPreferencesResponse"),
	)
	notifPrefsPutOperation := putOperation(
		"putNotificationPreferences",
		"Update per-profile notification schedule, APNs push category preferences (legacy Telegram opt-out is accepted and ignored)",
		"NotificationPreferencesRequest",
		jsonResponseRef("NotificationPreferencesResponse"),
	)
	notifPrefsPutOperation["parameters"] = []any{langParameter()}
	notifPrefsPutOperation["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid notification preference values.")
	sleepBalanceOperation := getOperation(
		"getSleepDurationBalance",
		"Transparent fourteen-period sleep-duration accounting relative to a manual goal",
		[]any{dateQueryParameter("date", "Optional tenant-local balance wake date in YYYY-MM-DD; defaults to today.")},
		jsonResponseRef("SleepDurationBalanceResponse"),
	)
	sleepBalanceOperation["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid date.")
	sleepNightsOperation := getOperation(
		"getSleepNights",
		"Per-night sleep stages with the canonical sleep-efficiency verdict",
		[]any{
			dateQueryParameter("from", "First wake date in YYYY-MM-DD. Defaults to 29 days before to."),
			dateQueryParameter("to", "Last wake date in YYYY-MM-DD. Defaults to tenant-local today."),
			plainStringQueryParameter("days", "Optional window of N wake dates (1 to 366) ending at to, in the account time zone; used when from is absent."),
			plainStringQueryParameter("latest", "Set to 1 to return only the newest night with sleep data regardless of age; from, to and days are ignored."),
		},
		jsonResponseRef("SleepNightsResponse"),
	)
	sleepNightsOperation["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid date range.")
	sleepComparisonOperation := getOperation(
		"getSleepDurationComparison", "Main-night duration compared with the preceding 30 calendar dates",
		[]any{dateQueryParameter("date", "Tenant-local wake date in YYYY-MM-DD. Defaults to today.")},
		jsonResponseRef("SleepDurationComparisonResponse"),
	)
	sleepComparisonOperation["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid date.")
	explanationOperation := getOperation(
		"getExplanation",
		"Server-localized explanation view-model for one value",
		[]any{
			requiredPathEnumParameter("key", "Explanation key, as announced by an explanation_key field.", explain.Keys...),
			dateQueryParameter("date", "Tenant-local date in YYYY-MM-DD. Defaults to the date of the current value."),
			langParameter(),
		},
		jsonResponseRef("ExplanationView"),
	)
	explanationOperation["description"] = explain.ContractNote
	screenOperation := getOperation(
		"getScreen",
		"Server-driven screen configuration: ordered blocks with server-computed values and texts",
		[]any{
			requiredPathEnumParameter("key", "Screen key.", ScreenKeys...),
			plainIntegerQueryParameter("days", "History window in calendar days. Allowed values depend on the screen: energy 7, 14 or 30 (default 14); section, metric and trends 7, 30 or 90 (default 30). An absent or unsupported value uses the screen default; the response echoes the value used in params.days."),
			langParameter(),
			plainStringQueryParameter("metric", "Metric screen identifier for catalog 6 or later. Unsupported identifiers return a disabled screen."),
			plainStringQueryParameter("section", "Section screen domain: cardio, activity, recovery or sleep (default recovery)."),
			plainIntegerQueryParameter("catalog", "Screen catalog the client understands. Absent or 1 means catalog v1; 2 through 9 select their respective catalogs. A value above the server maximum is treated as the maximum. An enabled response echoes the catalog used when it is 2 or more; a disabled response (enabled=false) carries no catalog. Content requires its catalog version or higher."),
		},
		jsonResponseRef("ScreenView"),
	)
	screenOperation["description"] = ScreenContractNote
	screenOperation["responses"].(map[string]any)["503"] = jsonErrorResponse("A source read failed; clients keep their last good screen.")
	screenOperation["responses"].(map[string]any)["404"] = jsonErrorResponse("Unknown screen key; clients show their built-in screen.")
	explanationOperation["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid date.")
	explanationOperation["responses"].(map[string]any)["404"] = jsonErrorResponse("Unknown key, or no explanation exists for that key and date.")
	sleepGoalGetOperation := getOperation(
		"getSleepGoal",
		"Effective manual sleep-duration goal",
		[]any{dateQueryParameter("date", "Optional tenant-local date in YYYY-MM-DD; defaults to today.")},
		jsonResponseRef("SleepGoalResponse"),
	)
	sleepGoalGetOperation["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid date.")
	sleepGoalPutOperation := putOperation(
		"putSleepGoal",
		"Set a manual versioned sleep-duration goal",
		"SleepGoalRequest",
		jsonResponseRef("SleepGoalResponse"),
	)
	sleepGoalPutOperation["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid effective date or goal hours outside 5 through 11.")
	addFact := putOperation("addPersonFact", "State or replace a fact starting today", "PersonFactRequest", jsonResponseRef("SettingsUpdateResponse"))
	addFact["responses"].(map[string]any)["400"] = jsonErrorResponse("Invalid code or duration.")
	forgetFact := getOperation("forgetPersonFact", "Forget an active fact", []any{map[string]any{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string", "format": "uuid"}}}, jsonResponseRef("SettingsUpdateResponse"))
	forgetFact["responses"].(map[string]any)["404"] = plainTextResponse("Active fact not found.")
	settingsPostOperation := putOperation("updateNotificationSettings", "Update tenant notification settings and preferred sleep source", "NotificationSettingsRequest", jsonResponseRef("SettingsUpdateResponse"))
	settingsPostOperation["responses"].(map[string]any)["400"] = plainTextResponse("Invalid JSON, unknown sleep source, daytime boolean, or daytime hours. Hours are 0 through 23 and start must differ from end.")

	catalog := metricReadOperation("listMetrics", "Localized metric catalog with coverage and units", []any{langParameter()}, jsonResponseRef("MetricCatalogResponse"))
	catalog["responses"].(map[string]any)["503"] = plainTextResponse("The metric catalog is being prepared. Retry after the Retry-After interval.")
	quantityView := enumQueryParameter("view", "full", "full", "quantity", "catalog")
	quantityView["description"] = "Select full history, combined-source quantities, or typed samples for one catalog ID. Incompatible query combinations return 400."
	bucket := optionalEnumQuery("bucket", "Time bucket. When omitted, the server chooses minute for one day, hour for up to 14 days, and day for longer ranges.", "minute", "hour", "day")
	aggregation := optionalEnumQuery("agg", "The quantity view uses the metric’s native SUM or AVG when omitted, and also accepts that explicit aggregation. MIN and MAX select the observed extrema. Other quantity aggregations return 400.", "AVG", "SUM", "MAX", "MIN")
	allRange := optionalEnumQuery("range", "All available dates through to, for the daily quantity view. Requires bucket=day and no from date.", "all")
	metricDataResponse := map[string]any{
		"description": "Full history by default. The catalog view returns typed samples, with no_row for an unsampled definition, missing for a null value, and an empty array when filters select no samples. Numeric samples include an exact decimal string. For combined daily steps in version 2, both views use the same daily quantity. The full view also retains observed extrema.",
		"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
			"anyOf": []any{schemaRef("MetricDataResponse"), schemaRef("MetricQuantityResponse"), schemaRef("CatalogSeriesResponse")},
		}}},
	}
	paths := map[string]any{
		"/api/metrics":        map[string]any{"get": catalog},
		"/api/metrics/latest": map[string]any{"get": metricReadOperation("getLatestMetricValues", "Latest value and unit of each measured metric", nil, jsonResponseRef("LatestMetricsResponse"))},
		"/api/sections":       map[string]any{"get": getOperation("listSections", "Localized sections available for navigation", []any{langParameter()}, jsonResponseRef("SectionsResponse"))},
		"/api/dashboard": map[string]any{
			"get": getOperation(
				"getDashboard",
				"Lean current-day metric dashboard",
				nil,
				jsonResponseRef("DashboardResponse"),
			),
		},
		"/api/health-briefing": map[string]any{
			"get": getOperation(
				"getHealthBriefing",
				"Rich current-day health briefing",
				[]any{langParameter()},
				jsonResponseRef("HealthBriefingResponse"),
			),
		},
		"/api/ai-briefing": map[string]any{
			"get": getOperation(
				"getAIBriefing",
				"Non-blocking cached AI narrative",
				[]any{
					langParameter(),
					dateQueryParameter("date", "Optional historical date. Past dates are cache-only and never trigger AI generation."),
				},
				jsonResponseRef("AIBriefingResponse"),
			),
		},
		"/api/reports/history": map[string]any{
			"get": getOperation("listReportHistory", "Archived report deliveries", []any{dateQueryParameter("from", "First local date, YYYY-MM-DD."), dateQueryParameter("to", "Last local date, YYYY-MM-DD."), plainStringQueryParameter("kind", "morning, evening, or proactive."), integerQueryParameter("limit", 20, 1, 100), plainStringQueryParameter("cursor", "Continuation cursor.")}, jsonResponseRef("ReportHistoryResponse")),
		},
		"/api/person-facts": map[string]any{
			"get":  getOperation("getPersonFacts", "Active facts and available options with inclusive local dates", []any{langParameter()}, jsonResponseRef("PersonFactsResponse")),
			"post": addFact,
		},
		"/api/person-facts/{id}": map[string]any{"delete": forgetFact},
		"/api/settings": map[string]any{
			"get":  getOperation("getNotificationSettings", "Tenant notification settings and available sleep sources", nil, jsonResponseRef("NotificationSettingsResponse")),
			"post": settingsPostOperation,
		},
		"/api/reports/history/{id}": map[string]any{
			"get": getOperation("getReportHistory", "Archived report details", []any{map[string]any{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string", "format": "uuid"}}}, jsonHistoryDetailResponse()),
		},
		"/api/inbox": map[string]any{
			"get": inboxListOperation,
		},
		"/api/inbox/pending": map[string]any{
			"get": inboxPendingOperation,
		},
		"/api/inbox/read-all": map[string]any{
			"post": inboxReadAllOperation,
		},
		"/api/inbox/{id}": map[string]any{
			"get": inboxItemOperation,
		},
		"/api/inbox/{id}/read": map[string]any{
			"post": inboxMarkReadOperation,
		},
		"/api/prompts/{prompt_id}/answer": map[string]any{
			"post": promptAnswerOperation(),
		},
		"/api/notifications/preferences": map[string]any{
			"get": notifPrefsGetOperation,
			"put": notifPrefsPutOperation,
		},
		"/api/push/devices": map[string]any{
			"post": pushDeviceRegisterOperation(),
		},
		"/api/push/devices/{device_id}": map[string]any{
			"delete": pushDeviceDeleteOperation(),
		},
		"/api/today-insights": map[string]any{
			"get": todayInsightsOperation,
		},
		"/api/readiness-history": map[string]any{
			"get": getOperation(
				"getReadinessHistory",
				"Readiness score history",
				[]any{integerQueryParameter("days", 30, 1, 365)},
				jsonResponseRef("ReadinessHistoryResponse"),
			),
		},
		"/api/energy-history": map[string]any{
			"get": energyOperation,
		},
		"/api/monitor-series": map[string]any{
			"get": monitorSeriesOperation,
		},
		"/api/derived-metrics": map[string]any{
			"get": derivedMetricsOperation,
		},
		"/api/explanations/{key}": map[string]any{"get": explanationOperation},
		"/api/screens/{key}":      map[string]any{"get": screenOperation},
		"/api/sleep/comparison":   map[string]any{"get": sleepComparisonOperation},
		"/api/sleep/nights":       map[string]any{"get": sleepNightsOperation},
		"/api/sleep/balance": map[string]any{
			"get": sleepBalanceOperation,
		},
		"/api/sleep/goal": map[string]any{
			"get": sleepGoalGetOperation,
			"put": sleepGoalPutOperation,
		},
		"/api/metrics/data": map[string]any{
			"get": metricReadOperation(
				"getMetricData",
				"Time-bucketed metric history",
				[]any{
					requiredStringQueryParameter("metric", "Canonical metric name."),
					dateQueryParameter("from", "Start date in YYYY-MM-DD."),
					dateQueryParameter("to", "End date in YYYY-MM-DD."),
					plainStringQueryParameter("days", "Optional window of N days (1 to 3660) ending at to (default today in the account time zone); used when from is absent."),
					bucket,
					aggregation,
					enumQueryParameter("by_source", "0", "0", "1"),
					quantityView, allRange,
					plainStringQueryParameter("date_field", "Catalog calendar dimension used for inclusive from/to filters. Defaults to date."),
					plainStringQueryParameter("limit", "Catalog page size from 1 to 256. Defaults to 50."),
					plainStringQueryParameter("cursor", "Opaque catalog continuation for the same tenant, metric and date filters. An expired cursor requires restarting pagination."),
				},
				metricDataResponse,
			),
		},
		"/api/metrics/range": map[string]any{
			"get": metricReadOperation(
				"getMetricRange",
				"Earliest and latest dates for a metric",
				[]any{requiredStringQueryParameter("metric", "Canonical metric name.")},
				jsonResponseRef("MetricRangeResponse"),
			),
		},
		"/api/section/{key}": map[string]any{
			"get": getOperation(
				"getSection",
				"Localized rule-based detail section",
				[]any{
					requiredPathEnumParameter("key", "Section key.", "sleep", "cardio", "activity", "recovery"),
					langParameter(),
				},
				jsonResponseRef("SectionResponse"),
			),
		},
		"/api/session": map[string]any{
			"get": getOperation(
				"getSession",
				"Authenticated browser capabilities",
				nil,
				jsonResponseRef("SessionResponse"),
			),
		},
	}
	addDeviceOperations(paths)
	addMaintenanceOperations(paths)
	return paths
}

func metricReadOperation(operationID, summary string, parameters []any, okResponse map[string]any) map[string]any {
	contractSchema := map[string]any{"type": "string", "enum": []string{"1", "2"}}
	parameters = append(parameters, map[string]any{
		"name": metriccontract.Header, "in": "header", "schema": contractSchema,
		"description": "Select the Health Sync metrics representation. Omission uses the installation default.",
	})
	okResponse["headers"] = map[string]any{
		metriccontract.Header: map[string]any{"description": "The metrics representation used in this response.", "schema": contractSchema},
	}
	op := getOperation(operationID, summary, parameters, okResponse)
	responses := op["responses"].(map[string]any)
	responses["400"] = plainTextResponse("Invalid metrics contract or query.")
	responses["406"] = plainTextResponse("The installation has disabled explicit version 1 reads.")
	if operationID == "getMetricData" {
		responses["503"] = jsonErrorResponse("Catalog reads unavailable for this profile.")
		responses["500"] = jsonErrorResponse("Catalog lookup failed.")
		responses["400"].(map[string]any)["content"].(map[string]any)["application/json"] = jsonErrorResponse("Invalid catalog query.")["content"].(map[string]any)["application/json"]
	}
	return op
}

func getOperation(operationID, summary string, parameters []any, okResponse map[string]any) map[string]any {
	op := map[string]any{
		"operationId": operationID,
		"summary":     summary,
		"responses": map[string]any{
			"200": okResponse,
			"401": jsonErrorResponse("Authentication required."),
			"500": plainTextResponse("The backend could not load or encode the tenant response."),
		},
	}
	if len(parameters) > 0 {
		op["parameters"] = parameters
	}
	return op
}

func jsonRequestBody(schema string) map[string]any {
	return map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": schemaRef(schema)}}}
}

func putOperation(operationID, summary, requestSchema string, okResponse map[string]any) map[string]any {
	return map[string]any{
		"operationId": operationID,
		"summary":     summary,
		"requestBody": jsonRequestBody(requestSchema),
		"responses": map[string]any{
			"200": okResponse,
			"401": jsonErrorResponse("Authentication required."),
			"500": plainTextResponse("The backend could not update or encode the tenant response."),
		},
	}
}

func promptAnswerOperation() map[string]any {
	return map[string]any{
		"operationId": "answerInboxPrompt",
		"summary":     "Submit a canonical answer for an active morning check-in prompt",
		"parameters": []any{
			map[string]any{
				"name":     "prompt_id",
				"in":       "path",
				"required": true,
				"schema":   map[string]any{"type": "string", "format": "uuid"},
			},
		},
		"requestBody": jsonRequestBody("PromptAnswerRequest"),
		"responses": map[string]any{
			"200": jsonResponseRef("PromptAnswerResponse"),
			"400": jsonErrorResponse("Invalid JSON, answer choice, or client channel."),
			"401": jsonErrorResponse("Authentication required."),
			"404": plainTextResponse("Unknown prompt or prompt belongs to another tenant."),
			"409": map[string]any{
				"description": "Prompt local date does not match tenant-local today; row left unchanged.",
				"content": map[string]any{
					"application/json": map[string]any{"schema": schemaRef("PromptExpiredResponse")},
				},
			},
			"500": jsonErrorResponse("The backend could not save the prompt answer."),
		},
	}
}

func pushDeviceRegisterOperation() map[string]any {
	return map[string]any{
		"operationId": "registerPushDevice",
		"summary":     "Register or refresh an iOS APNs device binding for the authenticated profile",
		"description": "An optional registration_attempt_id must be a UUIDv7. Retry the same request with that ID within seven days. Replays do not extend the registration lifetime.",
		"requestBody": jsonRequestBody("PushDeviceRegisterRequest"),
		"responses": map[string]any{
			"200": jsonResponseRef("PushDeviceRegisterResponse"),
			"400": jsonErrorResponse("Invalid JSON, device_id, apns_token, apns_env, bundle_id, locale, or registration_attempt_id."),
			"401": jsonErrorResponse("Authentication required."),
			"404": plainTextResponse("Direct APNs push is disabled for this profile or server."),
			"409": jsonErrorResponse("Registration attempt cancelled, expired, superseded, or already used by another request."),
			"500": jsonErrorResponse("The backend could not save the push device registration."),
		},
	}
}

func pushDeviceDeleteOperation() map[string]any {
	return map[string]any{
		"operationId": "deletePushDeviceBinding",
		"summary":     "Disable an iOS push binding or cancel a registration attempt",
		"description": "Supply exactly one of binding_id or registration_attempt_id. Cleanup works even when APNs delivery is disabled. Cancelling an attempt prevents late registration and only disables the version created by that attempt.",
		"parameters": []any{
			map[string]any{
				"name":     "device_id",
				"in":       "path",
				"required": true,
				"schema":   map[string]any{"type": "string", "format": "uuid"},
			},
			map[string]any{
				"name":        "binding_id",
				"in":          "query",
				"required":    false,
				"description": "Opaque binding UUID returned when this device registered with this profile.",
				"schema":      map[string]any{"type": "string", "format": "uuid"},
			},
			map[string]any{
				"name":        "registration_attempt_id",
				"in":          "query",
				"required":    false,
				"description": "UUIDv7 saved before sending the registration request.",
				"schema":      map[string]any{"type": "string", "format": "uuid"},
			},
		},
		"responses": map[string]any{
			"204": map[string]any{"description": "The binding is disabled, the attempt is cancelled, or the target is already absent."},
			"400": jsonErrorResponse("Invalid device_id, binding_id, or registration_attempt_id."),
			"401": jsonErrorResponse("Authentication required."),
			"409": jsonErrorResponse("Registration attempt belongs to another device."),
			"500": jsonErrorResponse("The backend could not complete push device cleanup."),
		},
	}
}

func jsonHistoryDetailResponse() map[string]any {
	return map[string]any{"description": "Archived content or metadata-only legacy delivery.", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"oneOf": []any{schemaRef("ReportHistoryDetail"), schemaRef("ReportHistoryItem")}}}}}
}

func jsonResponseRef(name string) map[string]any {
	return map[string]any{
		"description": "Successful tenant-scoped response.",
		"content": map[string]any{
			"application/json": map[string]any{"schema": schemaRef(name)},
		},
	}
}

func plainTextResponse(description string) map[string]any {
	return map[string]any{
		"description": description,
		"content": map[string]any{
			"text/plain": map[string]any{"schema": map[string]any{"type": "string"}},
		},
	}
}

func jsonErrorResponse(description string) map[string]any {
	return map[string]any{
		"description": description,
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []any{"error"},
					"properties": map[string]any{
						"error": map[string]any{"type": "string"},
					},
				},
			},
		},
	}
}

func schemaRef(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

func langParameter() map[string]any {
	return enumQueryParameter("lang", "en", "en", "ru", "sr")
}

func optionalEnumQuery(name, description string, values ...string) map[string]any {
	return map[string]any{"name": name, "in": "query", "description": description, "schema": map[string]any{"type": "string", "enum": values}}
}

func enumQueryParameter(name, defaultValue string, values ...string) map[string]any {
	enums := make([]any, 0, len(values))
	for _, value := range values {
		enums = append(enums, value)
	}
	return map[string]any{
		"name":        name,
		"in":          "query",
		"required":    false,
		"description": "Unsupported values are ignored and the server falls back to the documented default.",
		"schema": map[string]any{
			"type":    "string",
			"default": defaultValue,
			"enum":    enums,
		},
	}
}

func requiredEnumQueryParameter(name, description string, values ...string) map[string]any {
	parameter := enumQueryParameter(name, "", values...)
	parameter["required"] = true
	parameter["description"] = description
	schema := parameter["schema"].(map[string]any)
	delete(schema, "default")
	return parameter
}

func plainIntegerQueryParameter(name, description string) map[string]any {
	return map[string]any{
		"name":        name,
		"in":          "query",
		"required":    false,
		"description": description,
		"schema":      map[string]any{"type": "integer"},
	}
}

func plainStringQueryParameter(name, description string) map[string]any {
	return map[string]any{
		"name":        name,
		"in":          "query",
		"required":    false,
		"description": description,
		"schema": map[string]any{
			"type": "string",
		},
	}
}

func requiredStringQueryParameter(name, description string) map[string]any {
	parameter := plainStringQueryParameter(name, description)
	parameter["required"] = true
	return parameter
}

func dateQueryParameter(name, description string) map[string]any {
	parameter := plainStringQueryParameter(name, description)
	schema := parameter["schema"].(map[string]any)
	schema["format"] = "date"
	schema["pattern"] = `^\d{4}-\d{2}-\d{2}$`
	return parameter
}

func requiredDateQueryParameter(name, description string) map[string]any {
	parameter := dateQueryParameter(name, description)
	parameter["required"] = true
	return parameter
}

func requiredPathEnumParameter(name, description string, values ...string) map[string]any {
	parameter := requiredEnumQueryParameter(name, description, values...)
	parameter["in"] = "path"
	return parameter
}

func integerQueryParameter(name string, defaultValue, minimum, maximum int) map[string]any {
	return map[string]any{
		"name":     name,
		"in":       "query",
		"required": false,
		"schema": map[string]any{
			"type":    "integer",
			"default": defaultValue,
			"minimum": minimum,
			"maximum": maximum,
		},
	}
}

func reflectedSchema(value any) (map[string]any, error) {
	reflector := &jsonschema.Reflector{
		Mapper: func(t reflect.Type) *jsonschema.Schema {
			if t == reflect.TypeOf(uuid.UUID{}) {
				return &jsonschema.Schema{Type: "string", Format: "uuid"}
			}
			return nil
		},
		Anonymous:      true,
		DoNotReference: true,
	}
	schema := reflector.ReflectFromType(reflect.TypeOf(value))
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	removeSchemaMetadata(out)
	return out, nil
}

func removeSchemaMetadata(value any) {
	switch typed := value.(type) {
	case map[string]any:
		delete(typed, "$schema")
		delete(typed, "$id")
		for key, child := range typed {
			if key == "properties" {
				if properties, ok := child.(map[string]any); ok {
					for propertyName, propertySchema := range properties {
						if booleanSchema, ok := propertySchema.(bool); ok {
							if booleanSchema {
								properties[propertyName] = map[string]any{}
							} else {
								properties[propertyName] = map[string]any{"not": map[string]any{}}
							}
						}
					}
				}
			}
			removeSchemaMetadata(child)
		}
	case []any:
		for _, child := range typed {
			removeSchemaMetadata(child)
		}
	}
}

func setPropertyEnum(root any, path []string, values ...string) error {
	schema, ok := root.(map[string]any)
	if !ok {
		return fmt.Errorf("enum target %s: root is not a schema", strings.Join(path, "."))
	}
	for _, part := range path {
		properties, ok := schema["properties"].(map[string]any)
		if !ok {
			return fmt.Errorf("enum target %s: properties missing before %q", strings.Join(path, "."), part)
		}
		schema, ok = properties[part].(map[string]any)
		if !ok {
			return fmt.Errorf("enum target %s: property %q missing", strings.Join(path, "."), part)
		}
	}
	schema["enum"] = stringsToAny(values)
	return nil
}

// The reflector strips Go pointers. A required pointer serializes as null
// when the underlying observation is missing, including in embedded rows.
func describeNullablePointers(schema map[string]any, typ reflect.Type) {
	if schema == nil {
		return
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Slice, reflect.Array:
		items, _ := schema["items"].(map[string]any)
		describeNullablePointers(items, typ.Elem())
	case reflect.Map:
		element, _ := schema["additionalProperties"].(map[string]any)
		describeNullablePointers(element, typ.Elem())
	case reflect.Struct:
		properties, _ := schema["properties"].(map[string]any)
		if len(properties) == 0 {
			return
		}
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			name, opts, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.PkgPath != "" || name == "-" {
				continue
			}
			if field.Anonymous && name == "" {
				describeNullablePointers(schema, field.Type)
				continue
			}
			if name == "" {
				name = field.Name
			}
			child, _ := properties[name].(map[string]any)
			if field.Type.Kind() == reflect.Pointer && !strings.Contains(opts, "omitempty") {
				allowPropertyNull(schema, name)
			}
			describeNullablePointers(child, field.Type)
		}
	}
}

func allowPropertyNull(root any, property string) {
	schema, ok := root.(map[string]any)
	if !ok {
		return
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return
	}
	propertySchema, ok := properties[property].(map[string]any)
	if !ok {
		return
	}
	typeName, ok := propertySchema["type"].(string)
	if !ok {
		return
	}
	propertySchema["type"] = []any{typeName, "null"}
}

func allowNullableArrays(value any) {
	switch schema := value.(type) {
	case map[string]any:
		if typeName, ok := schema["type"].(string); ok && typeName == "array" {
			schema["type"] = []any{"array", "null"}
		}
		for _, child := range schema {
			allowNullableArrays(child)
		}
	case []any:
		for _, child := range schema {
			allowNullableArrays(child)
		}
	}
}

func setNestedPropertyEnum(root any, parent, child string, values ...string) error {
	schema, ok := root.(map[string]any)
	if !ok {
		return fmt.Errorf("enum target %s.%s: root is not a schema", parent, child)
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("enum target %s.%s: root properties missing", parent, child)
	}
	parentSchema, ok := properties[parent].(map[string]any)
	if !ok {
		return fmt.Errorf("enum target %s.%s: parent missing", parent, child)
	}
	target := parentSchema
	if items, ok := parentSchema["items"].(map[string]any); ok {
		target = findObjectSchema(items)
	} else {
		target = findObjectSchema(parentSchema)
	}
	if target == nil {
		return fmt.Errorf("enum target %s.%s: object schema missing", parent, child)
	}
	childProperties, ok := target["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("enum target %s.%s: child properties missing", parent, child)
	}
	childSchema, ok := childProperties[child].(map[string]any)
	if !ok {
		return fmt.Errorf("enum target %s.%s: child missing", parent, child)
	}
	childSchema["enum"] = stringsToAny(values)
	return nil
}

func findObjectSchema(schema map[string]any) map[string]any {
	if _, ok := schema["properties"]; ok {
		return schema
	}
	for _, keyword := range []string{"anyOf", "oneOf"} {
		options, _ := schema[keyword].([]any)
		for _, option := range options {
			candidate, _ := option.(map[string]any)
			if candidate == nil {
				continue
			}
			if found := findObjectSchema(candidate); found != nil {
				return found
			}
		}
	}
	return nil
}

func stringsToAny(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

// ValidateOpenAPI performs the repository's dependency-free structural checks.
// Full client generation is exercised by the frontend workspace in issue #213.
func ValidateOpenAPI(raw []byte) error {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if doc["openapi"] != OpenAPIVersion {
		return fmt.Errorf("openapi = %v, want %s", doc["openapi"], OpenAPIVersion)
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		return fmt.Errorf("paths missing")
	}
	components, ok := doc["components"].(map[string]any)
	if !ok {
		return fmt.Errorf("components missing")
	}
	schemas, ok := components["schemas"].(map[string]any)
	if !ok || len(schemas) == 0 {
		return fmt.Errorf("component schemas missing")
	}
	return validateRefs(doc, schemas)
}

func validateRefs(value any, schemas map[string]any) error {
	switch typed := value.(type) {
	case map[string]any:
		if ref, ok := typed["$ref"].(string); ok {
			const prefix = "#/components/schemas/"
			if !strings.HasPrefix(ref, prefix) {
				return fmt.Errorf("unsupported ref %q", ref)
			}
			if _, exists := schemas[strings.TrimPrefix(ref, prefix)]; !exists {
				return fmt.Errorf("unresolved ref %q", ref)
			}
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := validateRefs(typed[key], schemas); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := validateRefs(child, schemas); err != nil {
				return err
			}
		}
	}
	return nil
}

// CompatibleResponseContract checks that a current response schema still
// accepts every shape promised by a baseline schema. Additive properties are
// allowed; removed properties, removed required guarantees, narrowed types,
// narrowed enums, and removed nullability are rejected.
func CompatibleResponseContract(baseline, current []byte) error {
	var oldDoc, newDoc map[string]any
	if err := json.Unmarshal(baseline, &oldDoc); err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	if err := json.Unmarshal(current, &newDoc); err != nil {
		return fmt.Errorf("current: %w", err)
	}
	oldSchemas, err := componentSchemas(oldDoc)
	if err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	newSchemas, err := componentSchemas(newDoc)
	if err != nil {
		return fmt.Errorf("current: %w", err)
	}
	names := make([]string, 0, len(oldSchemas))
	for name := range oldSchemas {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		newSchema, ok := newSchemas[name]
		if !ok {
			return fmt.Errorf("schema %s removed", name)
		}
		if err := compatibleSchema("components.schemas."+name, oldSchemas[name], newSchema); err != nil {
			return err
		}
		if _, exact := exactTypeSchemas[name]; exact {
			if err := sameTypes("components.schemas."+name, oldSchemas[name], newSchema); err != nil {
				return err
			}
		}
	}
	if err := compatibleOperations(oldDoc, newDoc); err != nil {
		return err
	}
	return nil
}

// exactTypeSchemas are response schemas whose existing fields must keep their
// exact type sets. A screen client decodes them strictly, so even widening a
// field (for example making an array nullable) would break it.
var exactTypeSchemas = map[string]struct{}{"ScreenView": {}}

// sameTypes requires every baseline schema node to keep exactly its type set.
// New properties may still be added.
func sameTypes(path string, oldValue, newValue any) error {
	oldSchema, oldOK := oldValue.(map[string]any)
	newSchema, newOK := newValue.(map[string]any)
	if !oldOK || !newOK {
		return nil
	}
	oldTypes, newTypes := valueSet(oldSchema["type"]), valueSet(newSchema["type"])
	if !reflect.DeepEqual(oldTypes, newTypes) {
		return fmt.Errorf("%s.type changed from %v to %v", path, oldSchema["type"], newSchema["type"])
	}
	for _, key := range []string{"items", "additionalProperties"} {
		if err := sameTypes(path+"."+key, oldSchema[key], newSchema[key]); err != nil {
			return err
		}
	}
	oldProperties, _ := oldSchema["properties"].(map[string]any)
	newProperties, _ := newSchema["properties"].(map[string]any)
	names := make([]string, 0, len(oldProperties))
	for name := range oldProperties {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := sameTypes(path+".properties."+name, oldProperties[name], newProperties[name]); err != nil {
			return err
		}
	}
	return nil
}

func compatibleOperations(oldDoc, newDoc map[string]any) error {
	oldPaths, ok := oldDoc["paths"].(map[string]any)
	if !ok {
		return fmt.Errorf("baseline: paths missing")
	}
	newPaths, ok := newDoc["paths"].(map[string]any)
	if !ok {
		return fmt.Errorf("current: paths missing")
	}

	pathNames := make([]string, 0, len(oldPaths))
	for path := range oldPaths {
		pathNames = append(pathNames, path)
	}
	sort.Strings(pathNames)
	for _, path := range pathNames {
		oldPath, ok := oldPaths[path].(map[string]any)
		if !ok {
			return fmt.Errorf("paths.%s is not a path item", path)
		}
		newPath, ok := newPaths[path].(map[string]any)
		if !ok {
			return fmt.Errorf("path %s removed", path)
		}
		for _, method := range []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"} {
			oldOperation, exists := oldPath[method]
			if !exists {
				continue
			}
			newOperation, exists := newPath[method]
			if !exists {
				return fmt.Errorf("operation %s %s removed", strings.ToUpper(method), path)
			}
			oldOperationMap, oldOK := oldOperation.(map[string]any)
			newOperationMap, newOK := newOperation.(map[string]any)
			if !oldOK || !newOK {
				return fmt.Errorf("operation %s %s changed incompatibly", strings.ToUpper(method), path)
			}
			operationPath := "paths." + path + "." + method
			if err := compatibleSuccessResponse(operationPath, oldOperationMap, newOperationMap); err != nil {
				return err
			}
			if err := compatibleParameters(operationPath, oldOperationMap, newOperationMap); err != nil {
				return err
			}
		}
	}
	return nil
}

func compatibleSuccessResponse(path string, oldOperation, newOperation map[string]any) error {
	// A no-content delete has a status contract but no JSON schema.
	oldResponses, _ := oldOperation["responses"].(map[string]any)
	if oldResponses["200"] == nil && oldResponses["204"] != nil {
		newResponses, _ := newOperation["responses"].(map[string]any)
		if _, ok := newResponses["204"].(map[string]any); !ok {
			return fmt.Errorf("%s current: response 204 missing", path)
		}
		return nil
	}
	oldSchema, err := operationResponseSchema(oldOperation, "200")
	if err != nil {
		return fmt.Errorf("%s baseline: %w", path, err)
	}
	newSchema, err := operationResponseSchema(newOperation, "200")
	if err != nil {
		return fmt.Errorf("%s current: %w", path, err)
	}
	if err := requireSuperset(path+".responses.200.refs", referenceSet(oldSchema), referenceSet(newSchema)); err != nil {
		return err
	}
	if err := compatibleDiscriminatorMapping(path+".responses.200", oldSchema, newSchema); err != nil {
		return err
	}
	return compatibleSchema(path+".responses.200.schema", oldSchema, newSchema)
}

func operationResponseSchema(operation map[string]any, status string) (map[string]any, error) {
	responses, ok := operation["responses"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("responses missing")
	}
	response, ok := responses[status].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("response %s missing", status)
	}
	content, ok := response["content"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("response %s content missing", status)
	}
	mediaType, ok := content["application/json"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("response %s application/json missing", status)
	}
	schema, ok := mediaType["schema"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("response %s schema missing", status)
	}
	return schema, nil
}

func compatibleParameters(path string, oldOperation, newOperation map[string]any) error {
	oldParameters := parameterMap(oldOperation["parameters"])
	newParameters := parameterMap(newOperation["parameters"])
	keys := make([]string, 0, len(oldParameters))
	for key := range oldParameters {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		oldParameter := oldParameters[key]
		newParameter, ok := newParameters[key]
		if !ok {
			return fmt.Errorf("%s parameter %s removed", path, key)
		}
		oldRequired, _ := oldParameter["required"].(bool)
		newRequired, _ := newParameter["required"].(bool)
		if !oldRequired && newRequired {
			return fmt.Errorf("%s parameter %s became required", path, key)
		}
		oldSchema, oldOK := oldParameter["schema"].(map[string]any)
		newSchema, newOK := newParameter["schema"].(map[string]any)
		if oldOK && !newOK {
			return fmt.Errorf("%s parameter %s schema removed", path, key)
		}
		if oldOK {
			if err := compatibleSchema(path+".parameters."+key, oldSchema, newSchema); err != nil {
				return err
			}
		}
	}
	return nil
}

func parameterMap(value any) map[string]map[string]any {
	out := map[string]map[string]any{}
	parameters, _ := value.([]any)
	for _, rawParameter := range parameters {
		parameter, ok := rawParameter.(map[string]any)
		if !ok {
			continue
		}
		name, _ := parameter["name"].(string)
		location, _ := parameter["in"].(string)
		if name != "" && location != "" {
			out[location+":"+name] = parameter
		}
	}
	return out
}

func compatibleDiscriminatorMapping(path string, oldSchema, newSchema map[string]any) error {
	oldDiscriminator, _ := oldSchema["discriminator"].(map[string]any)
	if oldDiscriminator == nil {
		return nil
	}
	newDiscriminator, _ := newSchema["discriminator"].(map[string]any)
	if newDiscriminator == nil {
		return fmt.Errorf("%s discriminator removed", path)
	}
	if oldDiscriminator["propertyName"] != newDiscriminator["propertyName"] {
		return fmt.Errorf("%s discriminator property changed", path)
	}
	oldMapping, _ := oldDiscriminator["mapping"].(map[string]any)
	newMapping, _ := newDiscriminator["mapping"].(map[string]any)
	for key, oldRef := range oldMapping {
		if newMapping[key] != oldRef {
			return fmt.Errorf("%s discriminator mapping %q removed or changed", path, key)
		}
	}
	return nil
}

func referenceSet(value any) map[string]struct{} {
	out := map[string]struct{}{}
	var collect func(any)
	collect = func(candidate any) {
		switch typed := candidate.(type) {
		case map[string]any:
			if ref, ok := typed["$ref"].(string); ok {
				encoded, _ := json.Marshal(ref)
				out[string(encoded)] = struct{}{}
			}
			for _, child := range typed {
				collect(child)
			}
		case []any:
			for _, child := range typed {
				collect(child)
			}
		}
	}
	collect(value)
	return out
}

func componentSchemas(doc map[string]any) (map[string]any, error) {
	components, ok := doc["components"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("components missing")
	}
	schemas, ok := components["schemas"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("schemas missing")
	}
	return schemas, nil
}

func compatibleSchema(path string, oldValue, newValue any) error {
	oldSchema, oldOK := oldValue.(map[string]any)
	newSchema, newOK := newValue.(map[string]any)
	if !oldOK || !newOK {
		if !reflect.DeepEqual(oldValue, newValue) {
			return fmt.Errorf("%s changed incompatibly", path)
		}
		return nil
	}

	if err := requireSuperset(path+".type", valueSet(oldSchema["type"]), valueSet(newSchema["type"])); err != nil {
		return err
	}
	if err := requireSuperset(path+".enum", valueSet(oldSchema["enum"]), valueSet(newSchema["enum"])); err != nil {
		return err
	}
	if err := requireSuperset(path+".required", valueSet(oldSchema["required"]), valueSet(newSchema["required"])); err != nil {
		return err
	}

	oldProperties, _ := oldSchema["properties"].(map[string]any)
	newProperties, _ := newSchema["properties"].(map[string]any)
	propertyNames := make([]string, 0, len(oldProperties))
	for name := range oldProperties {
		propertyNames = append(propertyNames, name)
	}
	sort.Strings(propertyNames)
	for _, name := range propertyNames {
		newProperty, ok := newProperties[name]
		if !ok {
			return fmt.Errorf("%s.properties.%s removed", path, name)
		}
		if err := compatibleSchema(path+".properties."+name, oldProperties[name], newProperty); err != nil {
			return err
		}
	}

	for _, keyword := range []string{"items", "additionalProperties"} {
		if oldChild, exists := oldSchema[keyword]; exists {
			newChild, ok := newSchema[keyword]
			if !ok {
				return fmt.Errorf("%s.%s removed", path, keyword)
			}
			if err := compatibleSchema(path+"."+keyword, oldChild, newChild); err != nil {
				return err
			}
		}
	}
	for _, keyword := range []string{"anyOf", "oneOf"} {
		oldOptions, oldExists := oldSchema[keyword].([]any)
		if !oldExists {
			continue
		}
		newOptions, newExists := newSchema[keyword].([]any)
		if !newExists || len(newOptions) < len(oldOptions) {
			return fmt.Errorf("%s.%s narrowed", path, keyword)
		}
		for index, oldOption := range oldOptions {
			if index >= len(newOptions) {
				return fmt.Errorf("%s.%s[%d] removed", path, keyword, index)
			}
			if err := compatibleSchema(fmt.Sprintf("%s.%s[%d]", path, keyword, index), oldOption, newOptions[index]); err != nil {
				return err
			}
		}
	}
	return nil
}

func valueSet(value any) map[string]struct{} {
	out := map[string]struct{}{}
	switch typed := value.(type) {
	case string:
		encoded, _ := json.Marshal(typed)
		out[string(encoded)] = struct{}{}
	case []any:
		for _, item := range typed {
			encoded, _ := json.Marshal(item)
			out[string(encoded)] = struct{}{}
		}
	}
	return out
}

func requireSuperset(path string, oldValues, newValues map[string]struct{}) error {
	if len(oldValues) == 0 {
		return nil
	}
	for value := range oldValues {
		if _, ok := newValues[value]; !ok {
			return fmt.Errorf("%s removed %s", path, value)
		}
	}
	return nil
}

// EqualContract ignores no fields: generated output is deterministic and any
// drift must be reviewed explicitly.
func EqualContract(expected, actual []byte) bool {
	return bytes.Equal(expected, actual)
}
