package storage

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

const (
	SettingTodayInsightsB0Enabled = "today_insights_b0_enabled"
	SettingTodayInsightsB1Enabled = "today_insights_b1_enabled"
	// SettingTodayInsightsB1PreviewEnabled permits provider-backed B1 prose for
	// one tenant while its frozen-corpus product review is still in progress.
	// It is deliberately distinct from the release flag below: preview must
	// never be mistaken for a passing quality gate or roll out to another
	// tenant merely because the same installation has shared AI defaults.
	SettingTodayInsightsB1PreviewEnabled = "today_insights_b1_preview_enabled"
	SettingTodayInsightsB1QualityGate    = "today_insights_b1_quality_gate_v3"
	TodayInsightsB1QualityGateVersion    = "today-insights-b1-quality-gate-v3"
)

// TodayInsightsB1QualityGateApproval is durable, tenant-scoped evidence that
// the exact reviewed B1 corpus passed the product gate. It intentionally keeps
// only release metadata: the anonymized corpus and human review notes remain
// in their external review artifact and are never copied into tenant settings.
type TodayInsightsB1QualityGateApproval struct {
	Version            string `json:"version"`
	CorpusHash         string `json:"corpus_hash"`
	Provider           string `json:"provider"`
	Model              string `json:"model"`
	Reasoning          string `json:"reasoning"`
	MaxOutputTokens    int    `json:"max_output_tokens"`
	PromptRevision     string `json:"prompt_revision"`
	ClaimPacketVersion string `json:"claim_packet_version"`
	NarrativeVersion   string `json:"narrative_version"`
	ReviewFingerprint  string `json:"review_fingerprint"`
	ApprovedAt         string `json:"approved_at"`
}

func ValidateTodayInsightsB1QualityGateApproval(approval TodayInsightsB1QualityGateApproval) error {
	if approval.Version != TodayInsightsB1QualityGateVersion {
		return fmt.Errorf("unsupported B1 quality-gate version %q", approval.Version)
	}
	if len(approval.CorpusHash) != 64 {
		return fmt.Errorf("B1 quality-gate corpus hash must be SHA-256")
	}
	if _, err := hex.DecodeString(approval.CorpusHash); err != nil {
		return fmt.Errorf("decode B1 quality-gate corpus hash: %w", err)
	}
	if approval.CorpusHash != strings.ToLower(approval.CorpusHash) {
		return fmt.Errorf("B1 quality-gate corpus hash must be lowercase")
	}
	if strings.TrimSpace(approval.Provider) == "" || strings.TrimSpace(approval.Model) == "" {
		return fmt.Errorf("B1 quality-gate provider and model are required")
	}
	canonicalReasoning, err := TodayInsightsB1QualityGateReasoning(approval.Provider, approval.Model, approval.Reasoning)
	if err != nil {
		return err
	}
	if approval.Reasoning != canonicalReasoning {
		return fmt.Errorf("B1 quality-gate reasoning must match the provider capability")
	}
	if approval.MaxOutputTokens < 200 || approval.MaxOutputTokens > ai.DailyInsightMaxTokens {
		return fmt.Errorf("B1 quality-gate max_output_tokens must be in [200, %d]", ai.DailyInsightMaxTokens)
	}
	if strings.TrimSpace(approval.PromptRevision) == "" || strings.TrimSpace(approval.ClaimPacketVersion) == "" || strings.TrimSpace(approval.NarrativeVersion) == "" {
		return fmt.Errorf("B1 quality-gate prompt and narrative contract versions are required")
	}
	if len(approval.ReviewFingerprint) != 64 {
		return fmt.Errorf("B1 quality-gate review fingerprint must be SHA-256")
	}
	if _, err := hex.DecodeString(approval.ReviewFingerprint); err != nil || approval.ReviewFingerprint != strings.ToLower(approval.ReviewFingerprint) {
		return fmt.Errorf("B1 quality-gate review fingerprint must be lowercase SHA-256")
	}
	if _, err := time.Parse(time.RFC3339, approval.ApprovedAt); err != nil {
		return fmt.Errorf("parse B1 quality-gate approval time: %w", err)
	}
	return nil
}

// TodayInsightsB1QualityGateReasoning produces the stable review identity for
// a provider's reasoning setting. Providers without reasoning support must
// persist an empty value: a UI's stale "none" setting does not affect their
// output and must not make a valid Gemini review impossible to reuse.
func TodayInsightsB1QualityGateReasoning(providerID, model, reasoning string) (string, error) {
	provider, err := ai.GetProvider(providerID)
	if err != nil {
		return "", fmt.Errorf("resolve B1 quality-gate provider: %w", err)
	}
	return canonicalTodayInsightsB1Reasoning(provider.Descriptor(), model, reasoning)
}

func canonicalTodayInsightsB1Reasoning(descriptor ai.ProviderDescriptor, model, reasoning string) (string, error) {
	if !descriptor.SupportsReasoning {
		return "", nil
	}
	reasoning = strings.TrimSpace(reasoning)
	if reasoning == "" {
		if descriptor.ID == ai.ProviderGemini && strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gemini-3") {
			reasoning = ai.GeminiDefaultThinkingLevel(model)
		} else {
			reasoning = descriptor.DefaultReasoning
		}
	}
	if reasoning == "" {
		return "", fmt.Errorf("B1 quality-gate reasoning is required for provider %q", descriptor.ID)
	}
	if !ai.ValidReasoningEffortForProviderModel(descriptor.ID, model, reasoning) {
		return "", fmt.Errorf("invalid B1 quality-gate reasoning %q for provider %q", reasoning, descriptor.ID)
	}
	return reasoning, nil
}

// ResolveTodayInsightsB1ProviderConfig is the single configuration resolver
// for B1's review identity, cache fingerprint, and provider request. Keeping
// these values identical prevents an approval for a provider default from
// accidentally being reused with a differently normalized runtime request.
func ResolveTodayInsightsB1ProviderConfig(cfg AIConfig) (ai.Provider, ai.ProviderConfig, error) {
	provider, err := ai.GetProvider(cfg.Provider)
	if err != nil {
		return nil, ai.ProviderConfig{}, fmt.Errorf("resolve B1 provider: %w", err)
	}
	descriptor := provider.Descriptor()
	active := cfg.ActiveSettings()
	model := strings.TrimSpace(active.Model)
	if model == "" {
		model = descriptor.DefaultModel
	}
	if model == "" {
		return nil, ai.ProviderConfig{}, fmt.Errorf("B1 model is required for provider %q", cfg.Provider)
	}
	reasoning, err := canonicalTodayInsightsB1Reasoning(descriptor, model, active.ReasoningEffort)
	if err != nil {
		return nil, ai.ProviderConfig{}, err
	}
	maxOutputTokens := cfg.MaxOutputTokens
	if maxOutputTokens <= 0 || maxOutputTokens > ai.DailyInsightMaxTokens {
		maxOutputTokens = ai.DailyInsightMaxTokens
	}
	return provider, ai.ProviderConfig{
		APIKey:          active.APIKey,
		Model:           model,
		ReasoningEffort: reasoning,
		MaxOutputTokens: maxOutputTokens,
	}, nil
}

// TodayInsightsB1QualityGateApproval returns only a validated approval. A
// malformed or stale-looking setting is fail-closed: the factual Today
// snapshot remains available but no provider call is allowed.
func TodayInsightsB1QualityGateApprovalFor(s *DB) (TodayInsightsB1QualityGateApproval, bool) {
	var approval TodayInsightsB1QualityGateApproval
	if err := json.Unmarshal([]byte(s.GetSetting(SettingTodayInsightsB1QualityGate, "")), &approval); err != nil {
		return TodayInsightsB1QualityGateApproval{}, false
	}
	if err := ValidateTodayInsightsB1QualityGateApproval(approval); err != nil {
		return TodayInsightsB1QualityGateApproval{}, false
	}
	return approval, true
}

func (s *DB) SaveTodayInsightsB1QualityGateApproval(approval TodayInsightsB1QualityGateApproval) error {
	if err := ValidateTodayInsightsB1QualityGateApproval(approval); err != nil {
		return err
	}
	encoded, err := json.Marshal(approval)
	if err != nil {
		return fmt.Errorf("encode B1 quality-gate approval: %w", err)
	}
	return s.SaveSettings(map[string]string{SettingTodayInsightsB1QualityGate: string(encoded)})
}

// TodayInsightsB1QualityGateMatchesConfig prevents a review of one model from
// being silently reused after an Admin changes the active provider, model or
// reasoning. That change can alter the prose without changing a health fact,
// so it requires its own frozen-corpus review.
func TodayInsightsB1QualityGateMatchesConfig(approval TodayInsightsB1QualityGateApproval, cfg AIConfig) bool {
	if err := ValidateTodayInsightsB1QualityGateApproval(approval); err != nil || !cfg.Enabled() {
		return false
	}
	_, resolved, err := ResolveTodayInsightsB1ProviderConfig(cfg)
	if err != nil {
		return false
	}
	identity := ai.DailyInsightNarrativeSlotCurrentReviewIdentity()
	return approval.Provider == cfg.Provider && approval.Model == resolved.Model && approval.Reasoning == resolved.ReasoningEffort && approval.MaxOutputTokens == resolved.MaxOutputTokens &&
		approval.PromptRevision == identity.PromptRevision &&
		approval.ClaimPacketVersion == identity.ClaimPacketVersion &&
		approval.NarrativeVersion == identity.NarrativeVersion &&
		approval.ReviewFingerprint == identity.Fingerprint
}

func TodayInsightsB1ApprovedForConfig(s *DB, cfg AIConfig) bool {
	approval, approved := TodayInsightsB1QualityGateApprovalFor(s)
	return approved && TodayInsightsB1QualityGateMatchesConfig(approval, cfg)
}

const (
	TodayInsightsB1NarrativeModeDisabled = "disabled"
	TodayInsightsB1NarrativeModePreview  = "preview"
	TodayInsightsB1NarrativeModeApproved = "approved"
)

// TodayInsightsB0Enabled controls only the new canonical sleep claim/action.
// The factual answer ladder remains available regardless of this flag.
func TodayInsightsB0Enabled(s *DB) bool {
	return getSettingBool(s, SettingTodayInsightsB0Enabled, false)
}

// TodayInsightsB1Enabled is deliberately opt-in and additionally requires a
// durable approval of the frozen-corpus quality gate. A bare boolean cannot
// accidentally activate a provider after deployment.
func TodayInsightsB1Enabled(s *DB) bool {
	if !getSettingBool(s, SettingTodayInsightsB1Enabled, false) {
		return false
	}
	_, approved := TodayInsightsB1QualityGateApprovalFor(s)
	return approved
}

// TodayInsightsB1PreviewEnabled is a tenant-local operator preview. It is
// intentionally not an approval and does not change TodayInsightsB1Enabled.
func TodayInsightsB1PreviewEnabled(s *DB) bool {
	return getSettingBool(s, SettingTodayInsightsB1PreviewEnabled, false)
}

// TodayInsightsB1NarrativeMode is the sole runtime decision for provider
// calls. Approved rollout wins over a redundant preview flag; preview is
// otherwise available only to the tenant that explicitly enabled it.
func TodayInsightsB1NarrativeMode(s *DB, cfg AIConfig) string {
	if !cfg.Enabled() {
		return TodayInsightsB1NarrativeModeDisabled
	}
	if TodayInsightsB1Enabled(s) && TodayInsightsB1ApprovedForConfig(s, cfg) {
		return TodayInsightsB1NarrativeModeApproved
	}
	if TodayInsightsB1PreviewEnabled(s) {
		return TodayInsightsB1NarrativeModePreview
	}
	return TodayInsightsB1NarrativeModeDisabled
}

func TodayInsightsB1GenerationEnabled(s *DB, cfg AIConfig) bool {
	return TodayInsightsB1NarrativeMode(s, cfg) != TodayInsightsB1NarrativeModeDisabled
}

// NotifyConfig holds the per-weekday report schedule.
// It mirrors notify.Config but lives in storage to avoid import cycles.
type NotifyConfig struct {
	Lang               string
	Timezone           string
	MorningWeekdayHour int
	MorningWeekendHour int
	EveningWeekdayHour int
	EveningWeekendHour int
	DaytimeEnabled     bool
	DaytimeStartHour   int
	DaytimeEndHour     int
	// MorningCapHour is the deadline (24h clock, in Timezone) for the smart-retry
	// loop. Past this hour the morning report fires regardless of whether sleep
	// data has settled, with a stale-data banner. Defaults to MorningHour+4 with
	// a floor of 11 if unset.
	MorningCapHour int
}

const (
	SettingPushPrefMorningReport  = "push_pref_morning_report"
	SettingPushPrefEveningReport  = "push_pref_evening_report"
	SettingPushPrefCheckins       = "push_pref_checkins"
	SettingPushPrefDaytimeUpdates = "push_pref_daytime_updates"
	SettingPushPrefDigestsNudges  = "push_pref_digests_nudges"
)

// PushCategoryPreferences holds per-category APNs push opt-in flags for a profile.
// Disabling a category suppresses APNs push enqueueing while still publishing
// the card into the in-app Inbox.
type PushCategoryPreferences struct {
	MorningReport  bool
	EveningReport  bool
	Checkins       bool
	DaytimeUpdates bool
	DigestsNudges  bool
}

func PushPrefSettingKeyForKind(kind string) string {
	switch kind {
	case InboxKindMorningReport:
		return SettingPushPrefMorningReport
	case InboxKindEveningReport:
		return SettingPushPrefEveningReport
	case InboxKindPromptCheckin, InboxKindPromptWakeFeedback, InboxKindPromptContext:
		return SettingPushPrefCheckins
	case InboxKindSleepUpdate, InboxKindGuidanceChange:
		return SettingPushPrefDaytimeUpdates
	case InboxKindWeeklyDigest, InboxKindNudge:
		return SettingPushPrefDigestsNudges
	default:
		return ""
	}
}

func GetPushCategoryPreferences(s *DB) PushCategoryPreferences {
	if s == nil {
		return PushCategoryPreferences{
			MorningReport:  true,
			EveningReport:  true,
			Checkins:       true,
			DaytimeUpdates: true,
			DigestsNudges:  true,
		}
	}
	return PushCategoryPreferences{
		MorningReport:  getSettingBool(s, SettingPushPrefMorningReport, true),
		EveningReport:  getSettingBool(s, SettingPushPrefEveningReport, true),
		Checkins:       getSettingBool(s, SettingPushPrefCheckins, true),
		DaytimeUpdates: getSettingBool(s, SettingPushPrefDaytimeUpdates, true),
		DigestsNudges:  getSettingBool(s, SettingPushPrefDigestsNudges, true),
	}
}

func IsPushCategoryEnabled(s *DB, kind string) bool {
	key := PushPrefSettingKeyForKind(kind)
	if key == "" {
		return false
	}
	if s == nil {
		return true
	}
	return getSettingBool(s, key, true)
}

func pushPrefEnabledTx(ctx context.Context, tx pgx.Tx, kind string) bool {
	key := PushPrefSettingKeyForKind(kind)
	if key == "" {
		return false
	}
	var val string
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, key).Scan(&val)
	if errors.Is(err, pgx.ErrNoRows) || val == "" {
		return true
	}
	if err != nil {
		return false
	}
	b, err := strconv.ParseBool(val)
	if err != nil {
		return true
	}
	return b
}

// GetSettingExists reports whether a row for `key` exists in the
// settings table — regardless of whether the stored value is empty.
// Use when you need to distinguish "never set, fallback active" from
// "explicitly cleared to empty". The plain GetSetting helper collapses
// both into the fallback return, which is wrong for transitions where
// the empty-vs-absent distinction is the operator's intent (e.g.
// clearing a value that was sourced from env).
func (s *DB) GetSettingExists(key string) bool {
	var exists bool
	ctx, cancel := queryCtx()
	defer cancel()
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key = $1)`, key).Scan(&exists); err != nil {
		s.noteSwallowedUnitError(err)
		return false
	}
	return exists
}

// GetSetting returns the value for key, or fallback if not found.
//
// A database error other than "no rows" also yields the fallback (the
// signature cannot carry it) but is logged; callers that gate an expensive or
// non-idempotent action on a stored value must use GetSettingStrict.
func (s *DB) GetSetting(key, fallback string) string {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.GetSettingContext(ctx, key, fallback)
}

// GetSettingContext is GetSetting bounded by the caller's ctx, so a cancelled
// request or scheduler run stops the lookup. A cancelled lookup yields the
// fallback, like any other database error.
func (s *DB) GetSettingContext(ctx context.Context, key, fallback string) string {
	val, err := s.GetSettingStrictContext(ctx, key)
	if err != nil {
		log.Printf("GetSetting %s: %v", key, err)
		s.noteSwallowedUnitError(err)
		return fallback
	}
	if val == "" {
		return fallback
	}
	return val
}

// GetSettingStrict returns the stored value, "" when the key is absent or
// empty, and an error only for real database failures (pgx.ErrNoRows is not
// one).
func (s *DB) GetSettingStrict(key string) (string, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.GetSettingStrictContext(ctx, key)
}

// GetSettingStrictContext is GetSettingStrict bounded by the caller's ctx.
func (s *DB) GetSettingStrictContext(ctx context.Context, key string) (string, error) {
	var val *string
	if err := s.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, key).Scan(&val); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	if val == nil {
		return "", nil
	}
	return *val, nil
}

// SaveSettings upserts a map of key→value pairs into the settings table.
func (s *DB) SaveSettings(kv map[string]string) error {
	ctx, cancel := queryCtx()
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := writeSettings(ctx, tx, kv); err != nil {
		return err
	}
	return s.commitBriefingWrite(ctx, tx)
}

// SaveSettingsMarkingDirty writes kv like SaveSettings and, when a derived-result
// setting (prefix energy. or chronic_load.) actually changed value, marks the
// unsettled days dirty in the same transaction so the next maintenance pass
// recomputes them.
func (s *DB) SaveSettingsMarkingDirty(ctx context.Context, kv map[string]string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := s.writeSettingsMarkingDirty(ctx, tx, kv, func(key string) bool {
		return strings.HasPrefix(key, "energy.") || strings.HasPrefix(key, "chronic_load.")
	}); err != nil {
		return err
	}
	return s.commitBriefingWrite(ctx, tx)
}

type AIProviderSettings struct {
	APIKey          string
	Model           string
	ReasoningEffort string
}

// AIConfig holds provider-neutral generation parameters plus each adapter's
// saved credentials/model selection.
type AIConfig struct {
	lab                                          *InsightLabConfig
	labSlot                                      string
	labEvent                                     string
	labDays                                      int
	labKeys                                      map[string]string
	LetterEnabled                                bool
	ReviewProvider, ReviewModel, ReviewReasoning string
	Provider                                     string
	Providers                                    map[string]AIProviderSettings
	MaxOutputTokens                              int
	// ReaderGender is the gender the person of this profile chose to be addressed in.
	ReaderGender string
}

func (c AIConfig) SettingsFor(provider string) AIProviderSettings {
	if c.Providers == nil {
		return AIProviderSettings{}
	}
	return c.Providers[provider]
}

func (c *AIConfig) SetSettingsFor(provider string, settings AIProviderSettings) {
	if c.Providers == nil {
		c.Providers = make(map[string]AIProviderSettings)
	}
	c.Providers[provider] = settings
}

func (c AIConfig) ActiveSettings() AIProviderSettings {
	return c.SettingsFor(c.Provider)
}

// Enabled returns true when the active provider has an API key, and a model
// if the provider has no default one.
func (c AIConfig) Enabled() bool {
	active := c.ActiveSettings()
	if c.Provider == "" || active.APIKey == "" {
		return false
	}
	if strings.TrimSpace(active.Model) == "" {
		if provider, err := ai.GetProvider(c.Provider); err == nil && provider.Descriptor().DefaultModel == "" {
			return false
		}
	}
	return true
}

func cloneAIConfig(in AIConfig) AIConfig {
	out := in
	out.Providers = make(map[string]AIProviderSettings, len(in.Providers))
	for provider, settings := range in.Providers {
		out.Providers[provider] = settings
	}
	return out
}

func (c AIConfig) Clone() AIConfig {
	return cloneAIConfig(c)
}

// GetAIConfig builds an AIConfig from the settings table,
// falling back to the supplied env-derived defaults for any unset key.
func (s *DB) GetAIConfig(defaults AIConfig) AIConfig {
	out := cloneAIConfig(defaults)
	out.LetterEnabled = getSettingBool(s, "ai_letter_enabled", false)
	// An explicitly tenant-managed route must not inherit an external reviewer.
	if override := s.GetSetting("ai_provider", ""); override != "" {
		out.Provider = override
		out.ReviewProvider, out.ReviewModel, out.ReviewReasoning = "", "", ""
	}
	if out.Provider == "" {
		out.Provider = "gemini"
	}
	if s.GetSettingExists("ai_max_output_tokens") {
		out.MaxOutputTokens = getSettingInt(s, "ai_max_output_tokens", defaults.MaxOutputTokens)
	} else {
		out.MaxOutputTokens = getSettingInt(s, "gemini_max_tokens", defaults.MaxOutputTokens)
	}
	for provider, settings := range out.Providers {
		settings.APIKey = s.GetSetting(provider+"_api_key", settings.APIKey)
		settings.Model = s.GetSetting(provider+"_model", settings.Model)
		settings.ReasoningEffort = s.GetSetting(provider+"_reasoning_effort", settings.ReasoningEffort)
		out.SetSettingsFor(provider, settings)
	}
	out.ReaderGender = s.GetSetting(health.ReaderGenderSetting, "")
	s.loadLab(&out)
	return out
}

// GetNotifyConfig builds a NotifyConfig from the settings table,
// falling back to the supplied env-derived defaults for any unset key.
func (s *DB) GetNotifyConfig(defaults NotifyConfig) NotifyConfig {
	return s.getNotifyConfig(context.Background(), defaults, true)
}

// GetNotifyConfigContext is GetNotifyConfig bounded by the caller's ctx.
func (s *DB) GetNotifyConfigContext(ctx context.Context, defaults NotifyConfig) NotifyConfig {
	return s.getNotifyConfig(ctx, defaults, false)
}

// getNotifyConfig reads the settings. With perRead set every read gets its own
// bounded background ctx (the legacy behaviour); otherwise all share ctx.
func (s *DB) getNotifyConfig(ctx context.Context, defaults NotifyConfig, perRead bool) NotifyConfig {
	str := func(key, fb string) string {
		if perRead {
			return s.GetSetting(key, fb)
		}
		return s.GetSettingContext(ctx, key, fb)
	}
	return NotifyConfig{
		Lang:     str("report_lang", defaults.Lang),
		Timezone: str("timezone", defaults.Timezone),
		// Report hours are no longer owner-set: stored report_morning_*,
		// report_evening_*, report_daytime_*_hour and report_morning_cap values
		// are ignored. These are the fallbacks; ReportSchedule.Apply replaces
		// them with the profile's typical wake and bedtime (report_schedule.go).
		MorningWeekdayHour: FallbackMorningHour,
		MorningWeekendHour: FallbackMorningHour,
		EveningWeekdayHour: FallbackEveningHour,
		EveningWeekendHour: FallbackEveningHour,
		DaytimeEnabled:     parseSettingBool(str("report_daytime_enabled", ""), true),
		DaytimeStartHour:   FallbackDaytimeStartHour,
		DaytimeEndHour:     FallbackDaytimeEndHour,
	}
}

// GetSettingInt is the exported variant of getSettingInt for callers outside
// this package (notify/digest.go uses it for weekly-digest day-of-week).
func (s *DB) GetSettingInt(key string, fallback int) int {
	return getSettingInt(s, key, fallback)
}

func getSettingInt(s *DB, key string, fallback int) int {
	v := s.GetSetting(key, "")
	if v == "" {
		return fallback
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	return fallback
}

// getSettingBool reads a boolean setting. Accepts the standard
// `strconv.ParseBool` set ("true"/"false", "1"/"0", "TRUE"/"FALSE",
// etc.) — same flexibility as the rest of the Go toolchain. Falls
// back to the supplied `fallback` on missing key or unparseable
// value, NOT to zero-bool — important because callers like
// StressDrainEnabled default to false but other future bool flags
// might default to true.
func parseSettingBool(raw string, fallback bool) bool {
	if raw == "" {
		return fallback
	}
	if b, err := strconv.ParseBool(raw); err == nil {
		return b
	}
	return fallback
}

func getSettingBool(s *DB, key string, fallback bool) bool {
	return parseSettingBool(s.GetSetting(key, ""), fallback)
}
