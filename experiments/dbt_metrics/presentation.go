package dbtmetrics

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"maps"
	"slices"
	"sync"

	"gopkg.in/yaml.v3"
)

// The metric presentation catalog: reader-facing names, plain-language
// explanations, direction of "good" and the templates later layers fill in.
// Go embeds the YAML directly (same pattern as the HealthKit catalog) and dbt
// reads the same file from model meta, so there is one source of truth and no
// generated copy.

//go:embed models/metric_presentation.yml
var presentationCatalogYAML []byte

// InsightModelsRevision names the revision of the insight_* dbt models. Bump it
// whenever a model change alters results for unchanged inputs.
const InsightModelsRevision = "insight_models_v3"

// InsightPolicyRevision is the policy_rev of insight_day receipts: the hex
// sha256 of InsightModelsRevision, a newline and the canonical JSON of the
// insight_policy block of metric_presentation.yml (see insight_policy_rev.go).
// The dbt models read only that block, so reader texts elsewhere in the file
// do not change the revision. The tenant worker computes the same digest from
// the file in its image (insight_policy_rev in tenant_aggregate_worker.py) and
// computes only receipts of its own revision.
func InsightPolicyRevision() string {
	rev, err := insightPolicyRevision(presentationCatalogYAML)
	if err != nil {
		panic("insight policy revision: " + err.Error())
	}
	return rev
}

// PresentationLanguages are the supported reader languages. The first is the
// fallback.
var PresentationLanguages = []string{"en", "ru", "sr"}

// Localized is a text in each supported language.
type Localized struct {
	EN string `yaml:"en"`
	RU string `yaml:"ru"`
	SR string `yaml:"sr"`
}

// For returns the text for lang, falling back to English when it is empty or
// unknown.
func (l Localized) For(lang string) string {
	text := ""
	switch lang {
	case "ru":
		text = l.RU
	case "sr":
		text = l.SR
	}
	if text == "" {
		return l.EN
	}
	return text
}

// IsZero reports whether no language has text.
func (l Localized) IsZero() bool { return l == Localized{} }

// StateTexts holds one text per comparison state against the person's usual.
type StateTexts struct {
	Higher Localized `yaml:"higher"`
	Lower  Localized `yaml:"lower"`
	Usual  Localized `yaml:"usual"`
}

// PresentationFormat says how a value is rendered.
type PresentationFormat struct {
	Decimals   int  `yaml:"decimals"`
	Thousands  bool `yaml:"thousands"`
	DurationHM bool `yaml:"duration_hm"`
}

// PresentationSignificance holds the thresholds that make a change worth
// reporting.
type PresentationSignificance struct {
	RobustZ         float64 `yaml:"robust_z"`
	MinSamples      int     `yaml:"min_samples"`
	MinPersistDays  int     `yaml:"min_persist_days"`
	MaxDailyJumpPct float64 `yaml:"max_daily_jump_pct"`
}

// PresentationAxis is a fixed chart scale.
type PresentationAxis struct {
	Min float64 `yaml:"min"`
	Max float64 `yaml:"max"`
}

// PresentationTemplates are sentence templates with {name} {state} {value}
// {usual} placeholders.
type PresentationTemplates struct {
	Finding Localized `yaml:"finding"`
}

// PresentationEntry describes one metric or derived concept.
type PresentationEntry struct {
	Detail        *MetricDetailPolicy       `yaml:"detail"`
	Kind          string                    `yaml:"kind"`
	Audience      string                    `yaml:"audience"`
	GoodDirection string                    `yaml:"good_direction"`
	Name          Localized                 `yaml:"name"`
	ShortName     Localized                 `yaml:"short_name"`
	Plain         Localized                 `yaml:"plain"`
	GoodWhen      Localized                 `yaml:"good_when"`
	UnitLabel     Localized                 `yaml:"unit_label"`
	Format        *PresentationFormat       `yaml:"format"`
	Significance  *PresentationSignificance `yaml:"significance"`
	StateWords    *StateTexts               `yaml:"state_words"`
	SoWhat        *StateTexts               `yaml:"so_what"`
	Templates     *PresentationTemplates    `yaml:"templates"`
	Actions       []string                  `yaml:"actions"`
	CooldownDays  int                       `yaml:"cooldown_days"`
	AxisHint      *PresentationAxis         `yaml:"axis_hint"`
	ColorToken    string                    `yaml:"color_token"`
}

// InsightMonitorTile is the policy of one monitor tile of insight_day/1.
type InsightMonitorTile struct {
	Key     string `yaml:"key"`
	Domain  string `yaml:"domain"`
	Adverse string `yaml:"adverse"`
	// Good is the favourable direction (above or below); empty for a metric
	// whose good_direction is a target band or neutral.
	Good string `yaml:"good"`
	// PartialToday marks a value that Apple Health refines during the day:
	// from insight_day/4 the receipt day's own value is partial.
	PartialToday   bool    `yaml:"partial_today"`
	Category       string  `yaml:"category"`
	Signal         bool    `yaml:"signal"`
	MinDelta       float64 `yaml:"min_delta"`
	MaxJump        float64 `yaml:"max_jump"`
	Unit           string  `yaml:"unit"`
	Decimals       int     `yaml:"decimals"`
	Deviation      bool    `yaml:"deviation"`
	ExplanationKey string  `yaml:"explanation_key"`
}

// InsightTrendMetric is one metric that can produce a positive trend finding.
type InsightTrendMetric struct {
	Key            string  `yaml:"key"`
	Good           string  `yaml:"good"`
	MinDelta       float64 `yaml:"min_delta"`
	FindingKey     string  `yaml:"finding_key"`
	ExplanationKey string  `yaml:"explanation_key"`
}

// TrendsMetric is one metric of the trends overview. Good and Adverse are
// above, below or empty.
type TrendsMetric struct {
	Key      string  `yaml:"key"`
	Good     string  `yaml:"good"`
	Adverse  string  `yaml:"adverse"`
	MinDelta float64 `yaml:"min_delta"`
	Unit     string  `yaml:"unit"`
	Decimals int     `yaml:"decimals"`
}

// TrendsPolicy is the trends_policy block: the period comparison rule of the
// trends overview (macro trend_period_compare_v1).
type TrendsPolicy struct {
	Version  int            `yaml:"version"`
	SDFactor float64        `yaml:"sd_factor"`
	MinShare float64        `yaml:"min_share"`
	MinDays  int            `yaml:"min_days"`
	Metrics  []TrendsMetric `yaml:"metrics"`
}

// InsightPolicy holds the thresholds and rules the insight_* dbt models read
// at compile time. Its fields mirror insight_policy in the catalog file.
type InsightPolicy struct {
	Version        int                  `yaml:"version"`
	WindowDays     int                  `yaml:"window_days"`
	Z              float64              `yaml:"z"`
	MinSamples     int                  `yaml:"min_samples"`
	SleepMinNights int                  `yaml:"sleep_min_nights"`
	Monitor        []InsightMonitorTile `yaml:"monitor"`
	Signal         struct {
		Severity  float64 `yaml:"severity"`
		ZWeight   float64 `yaml:"z_weight"`
		ZBonusCap float64 `yaml:"z_bonus_cap"`
		Action    string  `yaml:"action"`
	} `yaml:"signal"`
	IllnessLike struct {
		MinCategories int     `yaml:"min_categories"`
		Severity      float64 `yaml:"severity"`
		Action        string  `yaml:"action"`
	} `yaml:"illness_like"`
	RecoveryStrain struct {
		Keys     []string `yaml:"keys"`
		Severity float64  `yaml:"severity"`
		Action   string   `yaml:"action"`
	} `yaml:"recovery_strain"`
	SleepDebt struct {
		Nights         int     `yaml:"nights"`
		TotalMin       float64 `yaml:"total_min"`
		MinShortNights int     `yaml:"min_short_nights"`
		Severity       float64 `yaml:"severity"`
		StepMin        float64 `yaml:"step_min"`
		BonusCap       float64 `yaml:"bonus_cap"`
		Action         string  `yaml:"action"`
	} `yaml:"sleep_debt"`
	// WeekShift is the former briefing alert of breathing and wrist temperature.
	WeekShift struct {
		RecentDays   int     `yaml:"recent_days"`
		BaselineDays int     `yaml:"baseline_days"`
		MinRecent    int     `yaml:"min_recent"`
		MinBaseline  int     `yaml:"min_baseline"`
		MinTotal     int     `yaml:"min_total"`
		SDFactor     float64 `yaml:"sd_factor"`
		Severity     float64 `yaml:"severity"`
		Action       string  `yaml:"action"`
		Metrics      []struct {
			Key        string `yaml:"key"`
			FindingKey string `yaml:"finding_key"`
			Domain     string `yaml:"domain"`
			Decimals   int    `yaml:"decimals"`
		} `yaml:"metrics"`
	} `yaml:"week_shift"`
	Trend struct {
		RecentDays    int                  `yaml:"recent_days"`
		BaselineDays  int                  `yaml:"baseline_days"`
		PersistDays   int                  `yaml:"persist_days"`
		MinRecent     int                  `yaml:"min_recent"`
		MinBaseline   int                  `yaml:"min_baseline"`
		SDFactor      float64              `yaml:"sd_factor"`
		CooldownDays  int                  `yaml:"cooldown_days"`
		MinReadiness  float64              `yaml:"min_readiness"`
		Severity      float64              `yaml:"severity"`
		SuppressModes []string             `yaml:"suppress_modes"`
		Metrics       []InsightTrendMetric `yaml:"metrics"`
	} `yaml:"trend"`
	Novelty struct {
		CooldownDays  int     `yaml:"cooldown_days"`
		ChronicStreak int     `yaml:"chronic_streak"`
		LookbackDays  int     `yaml:"lookback_days"`
		WeightNew     float64 `yaml:"weight_new"`
		WeightRepeat  float64 `yaml:"weight_repeat"`
		WeightChronic float64 `yaml:"weight_chronic"`
	} `yaml:"novelty"`
	Limits struct {
		SignalCards   int `yaml:"signal_cards"`
		PositiveCards int `yaml:"positive_cards"`
		ChronicLines  int `yaml:"chronic_lines"`
	} `yaml:"limits"`
	Evening struct {
		BufferMin int `yaml:"buffer_min"`
		RoundMin  int `yaml:"round_min"`
	} `yaml:"evening"`
	ModeActions map[string]string `yaml:"mode_actions"`
	// Presentation holds the verdict rules insight_day/3 publishes with its
	// result (and the values dbt derives from them). Clients apply them to the
	// request-time facts; they hold no thresholds of their own.
	Presentation InsightPresentationRules `yaml:"presentation"`
}

// InsightPresentationRules mirrors insight_policy.presentation.
type InsightPresentationRules struct {
	DayParts struct {
		MorningUntilHour int `yaml:"morning_until_hour"`
		DayUntilHour     int `yaml:"day_until_hour"`
	} `yaml:"day_parts"`
	StandIn struct {
		SameModeOnly            bool     `yaml:"same_mode_only"`
		DropKinds               []string `yaml:"drop_kinds"`
		DropOnReadinessMismatch bool     `yaml:"drop_on_readiness_mismatch"`
	} `yaml:"stand_in"`
	Night struct {
		DefaultWakeMin int `yaml:"default_wake_min"`
	} `yaml:"night"`
	Preliminary struct {
		CapModes map[string]string `yaml:"cap_modes"`
		Modes    []string          `yaml:"modes"`
	} `yaml:"preliminary"`
	UpdateReasons  []InsightUpdateRule `yaml:"update_reasons"`
	UpdateFallback string              `yaml:"update_fallback"`
}

// InsightUpdateRule is one "what changed" rule: Test is finding_appeared (Key
// is a finding key) or fact_changed (Key is a published fact).
type InsightUpdateRule struct {
	Reason      string `yaml:"reason"`
	Test        string `yaml:"test"`
	Key         string `yaml:"key"`
	NullChanges bool   `yaml:"null_changes"`
}

// MetricDetailPolicy binds a daily series to its interpretation in dbt.
type MetricDetailPolicy struct {
	Kind      string  `yaml:"kind"`
	Mode      string  `yaml:"mode"`
	Unit      string  `yaml:"unit"`
	Signed    bool    `yaml:"signed"`
	Threshold float64 `yaml:"threshold"`
}

// PresentationCatalog is the parsed catalog.
type PresentationCatalog struct {
	SchemaVersion int                  `yaml:"schema_version"`
	Phrases       map[string]Localized `yaml:"phrases"`
	Actions       map[string]Localized `yaml:"actions"`
	InsightPolicy *InsightPolicy       `yaml:"insight_policy"`
	InsightTexts  map[string]Localized `yaml:"insight_texts"`
	TrendsPolicy  *TrendsPolicy        `yaml:"trends_policy"`
	// Screens holds reader texts of server-driven screens: screen, then key.
	Screens map[string]map[string]Localized `yaml:"screens"`
	Entries map[string]PresentationEntry    `yaml:"entries"`
	// Conclusions words the one conclusion of the day.
	Conclusions ConclusionTexts `yaml:"conclusions"`
}

// ConclusionTexts words the day conclusion (day_conclusion_v1), the notes about
// a corrected one and the activity norm messages.
type ConclusionTexts struct {
	FactLabels   map[string]Localized         `yaml:"fact_labels"`
	Restrictions map[string]Localized         `yaml:"restrictions"`
	Restricted   map[string]ConclusionVariant `yaml:"restricted"`
	Kinds        map[string]ConclusionKind    `yaml:"kinds"`
	Reasons      map[string]Localized         `yaml:"reasons"`
	Known        map[string]Localized         `yaml:"known"`
	Repeats      map[string]RepeatText        `yaml:"repeats"`
	Updates      map[string]Localized         `yaml:"updates"`
	Norm         map[string]NormText          `yaml:"norm"`
}

// RepeatText says how often a reason held in the last two weeks. Nth holds the
// words for {nth}, from the second time on; a higher count is not mentioned.
type RepeatText struct {
	Text Localized   `yaml:"text"`
	Nth  []Localized `yaml:"nth"`
}

// ConclusionKind holds the words of one conclusion. Brief, Meaning and Action are
// what AI rewords; a kind without Brief always keeps its ready phrase. First is
// added on the first day of a conclusion and every third day after.
type ConclusionKind struct {
	Emoji         string              `yaml:"emoji"`
	Says          []string            `yaml:"says"`
	Brief         Localized           `yaml:"brief"`
	Meaning       Localized           `yaml:"meaning"`
	DayMeaning    Localized           `yaml:"day_meaning"` // after the morning
	Action        Localized           `yaml:"action"`
	EveningAction Localized           `yaml:"evening_action"`
	Short         bool                `yaml:"short"`
	First         Localized           `yaml:"first"`
	Variants      []ConclusionVariant `yaml:"variants"`
	Evening       []ConclusionVariant `yaml:"evening"`
}

// ConclusionVariant is one ready wording: the text follows the reasons.
type ConclusionVariant struct {
	Title Localized `yaml:"title"`
	Text  Localized `yaml:"text"`
}

// NormText announces a moved activity norm. Steps has {from} and {to}.
type NormText struct {
	Emoji string    `yaml:"emoji"`
	Title Localized `yaml:"title"`
	Text  Localized `yaml:"text"`
	Steps Localized `yaml:"steps"`
}

// InsightText returns the reader text of an insight_day/1 key (verdict titles,
// reasons, finding lines, monitor words) in lang, and false when the key is
// not in the catalog.
func (c *PresentationCatalog) InsightText(key, lang string) (string, bool) {
	text, ok := c.InsightTexts[key]
	if !ok {
		return "", false
	}
	return text.For(lang), true
}

// TrendsScreenTextKeys lists the required localized Trends texts.
var TrendsScreenTextKeys = []string{
	"title", "series", "today", "latest", "history", "sections", "no_trend", "unchanged", "period", "higher_one", "higher_few", "higher_many", "lower_one", "lower_few", "lower_many",
	// Catalog v10 overview.
	"compare", "compare_note", "metric_readiness", "metric_sleep_duration", "metric_energy", "metric_steps", "metric_exercise", "metric_load", "metric_day_stress", "coverage", "value_label", "baseline_label", "change_label",
	"status_better", "status_worse", "status_up", "status_down", "status_stable", "status_insufficient",
	"headline_up", "headline_down", "headline_body", "headline_stable", "headline_stable_body",
	"headline_insufficient", "headline_insufficient_body", "sleep_history", "sleep_series",
}

// SectionScreenTextKeys lists the localized headings and ring caption.
var SectionScreenTextKeys = []string{"overview", "how_it_works", "recovery_scale", "why"}

var MetricScreenTextKeys = []string{"dated_entries", "logged_change", "fact_high", "fact_low", "fact_previous", "fact_up", "fact_down", "record_day", "record_unit", "limited_history", "raw_about", "coverage", "steps", "bpm", "metres", "personal", "more", "less", "same", "hourly", "daily", "night", "related", "resting", "basis", "wake", "night_mean", "walk", "about", "about_rest", "about_steps", "about_night", "band", "band_steps", "week", "paired", "steady_week", "below_band", "above_band", "pair_resting_heart_rate", "pair_night_heart_rate", "pair_step_count", "pair_load_up", "pair_load_down", "pair_sleep_up", "pair_sleep_down", "pair_recovery"}

// TodayScreenTextKeys lists the required reader texts under screens.today.
var TodayScreenTextKeys = []string{
	"title",
	"energy",
	"partial_score",
	"energy_dated",
	"of_100",
	"morning",
	"why",
	"pending",
	"findings",
	"monitor",
	"empty_monitor",
	"alerts",
	"load",
	"load_dated",
	"load_of_usual",
	"load_above",
	"recovery",
	"sleep_quality",
	"sleep_quality_dated",
	"stress",
	"stress_elevated",
	"night",
	"night_sleep",
	"night_hrv",
	"night_hr",
	"night_of_100",
	"night_points",
	"night_ms",
	"night_bpm",
	"preliminary",
}

// SleepScreenTextKeys are the texts the Sleep screen requires under
// screens.sleep; the composer and the catalog tests share this list.
var SleepScreenTextKeys = []string{
	"title", "hero_duration_caption", "delta_less", "delta_more", "delta_usual",
	"hero_accessibility", "why", "preliminary", "efficiency", "awake",
	"structure_title", "stages_not_measured", "stages_chart_title",
	"stages_chart_accessibility", "source_title",
}

// EnergyScreenTextKeys are the required reader texts under screens.energy.
var EnergyScreenTextKeys = []string{"title", "current", "unavailable", "why", "morning", "drain", "strain", "stress", "history", "history_empty", "details", "day_stress", "stress_elevated", "stress_accruing", "stress_accruing_short", "stress_preliminary", "stress_cold_baseline", "stress_insufficient", "stress_missing_steps", "stress_none"}

// ScreenText returns the text of a screen in lang (English when lang has no
// text), and false when the screen or key is not in the catalog.
func (c *PresentationCatalog) ScreenText(screen, key, lang string) (string, bool) {
	text, ok := c.Screens[screen][key]
	if !ok {
		return "", false
	}
	return text.For(lang), true
}

// Entry returns the entry for a metric or concept id.
func (c *PresentationCatalog) Entry(id string) (PresentationEntry, bool) {
	entry, ok := c.Entries[id]
	return entry, ok
}

// Resolve returns the entry for a metric id, following a historical alias to
// its canonical key when the id itself has no entry.
func (c *PresentationCatalog) Resolve(id string) (PresentationEntry, bool) {
	if entry, ok := c.Entries[id]; ok {
		return entry, true
	}
	entry, ok := c.Entries[CanonicalHealthKitKey(id)]
	return entry, ok
}

// ShortName returns the compact name of an entry (chart legends, digests),
// falling back to the full name, and false when the id is not catalogued.
func (c *PresentationCatalog) ShortName(id, lang string) (string, bool) {
	entry, ok := c.Resolve(id)
	if !ok {
		return "", false
	}
	if short := entry.ShortName.For(lang); short != "" {
		return short, true
	}
	return entry.Name.For(lang), true
}

// IDs returns every entry id in sorted order.
func (c *PresentationCatalog) IDs() []string { return slices.Sorted(maps.Keys(c.Entries)) }

// Name returns the reader-facing name of an entry, and false when the id is
// not in the catalog (callers keep their own fallback).
func (c *PresentationCatalog) Name(id, lang string) (string, bool) {
	entry, ok := c.Resolve(id)
	if !ok {
		return "", false
	}
	return entry.Name.For(lang), true
}

var presentationCatalog = sync.OnceValue(loadPresentationCatalog)

// Presentation returns the embedded presentation catalog. It panics on a
// malformed file, like the other embedded catalogs; tests keep that from
// reaching a release.
func Presentation() *PresentationCatalog { return presentationCatalog() }

// PresentationDigest is the sha256 of the embedded catalog file. Layers that
// must notice a copy or threshold change (a policy revision) hash it.
func PresentationDigest() string {
	sum := sha256.Sum256(presentationCatalogYAML)
	return hex.EncodeToString(sum[:])
}

func loadPresentationCatalog() *PresentationCatalog {
	catalog, err := parsePresentationCatalog(presentationCatalogYAML)
	if err != nil {
		panic("invalid embedded metric presentation catalog: " + err.Error())
	}
	return catalog
}

func parsePresentationCatalog(data []byte) (*PresentationCatalog, error) {
	var document struct {
		Version int `yaml:"version"`
		Models  []struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description"`
			Config      struct {
				Meta struct {
					Presentation *PresentationCatalog `yaml:"health_presentation"`
				} `yaml:"meta"`
			} `yaml:"config"`
		} `yaml:"models"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	for _, model := range document.Models {
		if model.Name == "semantic_metric_presentation_v1" && model.Config.Meta.Presentation != nil {
			return model.Config.Meta.Presentation, nil
		}
	}
	return nil, errMissingPresentationModel
}

type presentationError string

func (e presentationError) Error() string { return string(e) }

const errMissingPresentationModel = presentationError("model semantic_metric_presentation_v1 with health_presentation meta not found")
