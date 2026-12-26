// Package api owns the stable transport envelopes shared by browser and
// native clients. Business logic stays in health/storage; this package only
// describes JSON sent over the public client API.
package api

import (
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
	"time"
)

// SessionResponse exposes only browser capabilities derived from the
// authenticated request context. It intentionally contains no tenant identity
// or selector.
type SessionResponse struct {
	IsAdmin bool `json:"is_admin"`
}

type NotificationSettingsResponse struct {
	PreferredSleepSource string   `json:"preferred_sleep_source"`
	SleepSources         []string `json:"sleep_sources"`
	ReportLang           string   `json:"report_lang"`
	Timezone             string   `json:"timezone"`
	// ReaderGender is the grammatical gender of the texts: masculine, feminine, or
	// absent when they avoid showing one.
	ReaderGender     string `json:"reader_gender,omitempty" jsonschema:"enum=masculine,enum=feminine"`
	MorningWeekday   int    `json:"report_morning_weekday"`
	MorningWeekend   int    `json:"report_morning_weekend"`
	EveningWeekday   int    `json:"report_evening_weekday"`
	EveningWeekend   int    `json:"report_evening_weekend"`
	DaytimeEnabled   bool   `json:"report_daytime_enabled"`
	DaytimeStartHour int    `json:"report_daytime_start_hour"`
	DaytimeEndHour   int    `json:"report_daytime_end_hour"`
	Username         string `json:"username,omitempty"`
	Tenant           string `json:"tenant,omitempty"`
	IsAdmin          *bool  `json:"is_admin,omitempty"`
	// DeviceID is the id of the device key that made the request, absent for
	// a shared key or a browser. A phone registers for push under this id.
	DeviceID string `json:"device_id,omitempty" jsonschema:"format=uuid"`
}

// Settings updates retain the existing partial map-of-strings wire contract.
type NotificationSettingsRequest map[string]string

type SettingsUpdateResponse struct {
	Status string `json:"status"`
}

// AIBriefingSection is one localized, ordered AI narrative block.
type AIBriefingSection struct {
	Key    string `json:"key"`
	Header string `json:"header"`
	Body   string `json:"body"`
}

// AIBriefingResponse is the non-blocking AI briefing transport shape.
//
// Sections is the canonical extensible representation. Insight, Blocks, and
// the four named block fields remain additive compatibility surfaces for
// already-released web and iOS clients.
type PreviousAIBriefing struct {
	SourceDate  string     `json:"source_date"`
	Text        string     `json:"text"`
	GeneratedAt *time.Time `json:"generated_at,omitempty"`
}

type AIBriefingResponse struct {
	Generation       *storage.AIGenerationStatus `json:"generation,omitempty"`
	Previous         *PreviousAIBriefing         `json:"previous,omitempty"`
	Date             string                      `json:"date"`
	Lang             string                      `json:"lang" jsonschema:"enum=en,enum=ru,enum=sr"`
	Insight          string                      `json:"insight"`
	Sections         []AIBriefingSection         `json:"sections"`
	Blocks           map[string]string           `json:"blocks"`
	Sleep            string                      `json:"sleep"`
	Yesterday        string                      `json:"yesterday"`
	Recovery         string                      `json:"recovery"`
	Recommend        string                      `json:"recommendation"`
	Summary          string                      `json:"summary"`
	Generating       bool                        `json:"generating"`
	Disabled         bool                        `json:"disabled"`
	DecisionID       string                      `json:"decision_id,omitempty"`
	FreshForDecision bool                        `json:"fresh_for_decision"`
	UpdatedAt        *time.Time                  `json:"updated_at,omitempty"`
	Plan             *AIBriefingPlan             `json:"plan,omitempty"`
}

// AIBriefingPlan is the sole actionable AI explanation for the current
// DailyDecision. Its title/action remain server-owned; AI supplies the body.
type AIBriefingPlan struct {
	Title        string   `json:"title"`
	Body         string   `json:"body"`
	EvidenceKeys []string `json:"evidence_keys,omitempty"`
}

// TodayInsightsGeneration keeps presentation clients independent from provider
// implementation details. The factual snapshot remains renderable in every
// state, including disabled or failed narrative generation.
type TodayInsightsGeneration struct {
	State             string                       `json:"state" jsonschema:"enum=cold,enum=generating,enum=ready,enum=failed,enum=disabled"`
	NarrativeMode     string                       `json:"narrative_mode" jsonschema:"enum=disabled,enum=preview,enum=approved"`
	FreshForSnapshot  bool                         `json:"fresh_for_snapshot"`
	RetryAfterSeconds int                          `json:"retry_after_seconds,omitempty"`
	Slots             []TodayInsightSlotGeneration `json:"slots,omitempty"`
}

// TodayInsightSlotGeneration lets a client refresh only the narrative area
// whose evidence changed. State remains additive: older clients may continue
// to use the aggregate Generation state.
type TodayInsightSlotGeneration struct {
	ReasonCode        string     `json:"reason_code,omitempty"`
	LastAttemptAt     *time.Time `json:"last_attempt_at,omitempty"`
	LastSuccessAt     *time.Time `json:"last_success_at,omitempty"`
	Key               string     `json:"key" jsonschema:"enum=overall,enum=sleep,enum=recovery,enum=energy"`
	State             string     `json:"state" jsonschema:"enum=cold,enum=generating,enum=ready,enum=failed,enum=disabled"`
	FreshForSnapshot  bool       `json:"fresh_for_snapshot"`
	RetryAfterSeconds int        `json:"retry_after_seconds,omitempty"`
}

// TodayInsightsResponse is today-only. It intentionally embeds the server
// factual snapshot; no tenant selector or historical date is accepted.
type TodayInsightsResponse struct {
	// Opt-in Today composition. Older clients continue to load these separately.
	Briefing *health.BriefingResponse `json:"briefing,omitempty"`
	Screen   *ScreenView              `json:"screen,omitempty"`
	*health.DailyInsightSnapshot
	Generation TodayInsightsGeneration `json:"generation"`
	// Verdict, Monitor, Lines and Evening come from one insight_day
	// revision (insights v2). All are optional: released clients ignore them
	// and read primary, changes and domains, which carry the same revision.
	DayStory *health.DayStory            `json:"day_story,omitempty"`
	Verdict  *health.InsightVerdict      `json:"verdict,omitempty"`
	Monitor  []health.InsightMonitorTile `json:"monitor,omitempty"`
	Findings []health.InsightFinding     `json:"findings,omitempty"`
	Lines    []health.InsightFinding     `json:"lines,omitempty"`
	Evening  *health.InsightEvening      `json:"evening,omitempty"`
	// NormChange is present for three days after the activity norm moved.
	NormChange *health.NormChange `json:"norm_change,omitempty"`
}

// NewAIBriefingResponse keeps every compatibility representation sourced from
// the same block map so canonical and legacy fields cannot drift.
func NewAIBriefingResponse(
	date string,
	lang string,
	insight string,
	sections []AIBriefingSection,
	blocks map[string]string,
	generating bool,
	disabled bool,
) AIBriefingResponse {
	summary := blocks["SYNTHESIS"]
	recommendation := blocks["RECOMMENDATION"]
	if recommendation == "" {
		recommendation = summary
	}
	return AIBriefingResponse{
		Date:       date,
		Lang:       lang,
		Insight:    insight,
		Sections:   sections,
		Blocks:     blocks,
		Sleep:      blocks["SLEEP"],
		Yesterday:  blocks["YESTERDAY"],
		Recovery:   blocks["RECOVERY"],
		Recommend:  recommendation,
		Summary:    summary,
		Generating: generating,
		Disabled:   disabled,
	}
}

// ReadinessHistoryResponse wraps readiness points so the response can grow
// additively without changing the top-level JSON kind.
//
// Provenance is the origin of the scores: "go" or "dbt" (published decisions
// supplied every score in the window). Bands are derived from scores by the
// server and are not separately attributed. Omitted when unrecorded, such as
// for a cached history.
type ReadinessHistoryResponse struct {
	Points     []health.ReadinessPoint `json:"points"`
	Provenance string                  `json:"provenance,omitempty"`
	// Change is last minus first score over Points; omitted below two points.
	Change *ReadinessChange `json:"change,omitempty"`
}

// EnergyHistoryDayResponse is the legacy day-level EnergyBank history shape.
type EnergyHistoryDayResponse struct {
	Granularity string                       `json:"granularity" jsonschema:"enum=day"`
	Points      []storage.EnergyHistoryPoint `json:"points"`
	// Days is the resolved row limit (default 14, at most 365). From and To are
	// the first and last date of the returned points; omitted without points.
	Days int    `json:"days,omitempty"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// EnergyHistoryHourResponse is the EnergyBank v2 intraday history shape.
type EnergyHistoryHourResponse struct {
	Granularity    string                        `json:"granularity" jsonschema:"enum=hour"`
	FormulaVersion int                           `json:"formula_version"`
	Points         []storage.EnergySnapshotPoint `json:"points"`
}

// ReportHistoryResponse lists immutable archived reports and metadata-only legacy deliveries.
type ReportHistoryResponse struct {
	Items      []storage.ReportHistoryItem `json:"items"`
	NextCursor string                      `json:"next_cursor,omitempty"`
}
