// Package explain turns already-computed Health values into a small, fixed,
// client-agnostic explanation view-model.
//
// Contract rules (also published in the OpenAPI description):
//   - A response is a list of blocks. v1 defines six block types: equation,
//     contributions, changes, facts, notes, text. v2 adds "summary", which is
//     always the first block, and the optional "level" of a block.
//   - Clients MUST skip block types they do not know and MUST ignore unknown
//     fields. New block types are added in later contract versions; presenters
//     therefore keep the v1 blocks in their v1 order after the summary.
//   - Every number a client shows arrives as a pre-formatted string in a
//     "text" field. The numeric "value" of an item exists only to size a bar.
//     Clients never calculate, round or localize numbers.
//   - "tone" is a meaning, not a colour: positive, negative, neutral, warning
//     or info. Clients map it to their design system.
//   - All wording is localized on the server (en, ru, sr).
package explain

// Block types of contract v1.
const (
	BlockEquation      = "equation"
	BlockContributions = "contributions"
	BlockChanges       = "changes"
	BlockFacts         = "facts"
	BlockNotes         = "notes"
	BlockText          = "text"
	// BlockSummary (contract v2) is one plain sentence about what the number
	// means for the person plus an action. It always comes first.
	BlockSummary = "summary"
)

// Disclosure levels (contract v2). Level 1 is the summary, level 2 the
// factors with reader-facing names, level 3 the technical detail that new
// clients keep collapsed.
const (
	LevelSummary = 1
	LevelFactors = 2
	LevelDetails = 3
)

// Tones. Meaning only; clients choose colours.
const (
	TonePositive = "positive"
	ToneNegative = "negative"
	ToneNeutral  = "neutral"
	ToneWarning  = "warning"
	ToneInfo     = "info"
)

// Explanation keys served by GET /api/explanations/{key}.
const (
	KeyReadiness     = "readiness"
	KeySleepDuration = "sleep_duration"
	KeyEnergy        = "energy"
	KeyRestingHR     = "resting_hr"
	KeyHRV           = "hrv"
	KeySleepScore    = "sleep_score"
	KeySleepNeed     = "sleep_need"
	// KeySectionSleep and KeySectionRecovery explain the status of the sleep and
	// recovery sections of the dashboard.
	KeySectionSleep    = "section_sleep"
	KeySectionRecovery = "section_recovery"
)

// Keys lists every explanation key the operation serves, in display order.
var Keys = []string{KeyReadiness, KeySleepDuration, KeyEnergy, KeyRestingHR, KeyHRV, KeySleepScore, KeySleepNeed, KeySectionSleep, KeySectionRecovery}

// Rule versions of the explanations that have no rule version of their own
// in the source object. They change only when the wording rules change.
const (
	EnergyRuleVersion     = "energy_explanation_v1"
	VitalRuleVersion      = "vital_explanation_v1"
	SleepScoreRuleVersion = "sleep_score_explanation_v1"
	SleepNeedRuleVersion  = "sleep_need_explanation_v1"
	SectionRuleVersion    = "section_explanation_v1"
)

// ExplanationView is the response of GET /api/explanations/{key}.
type ExplanationView struct {
	Key         string `json:"key"`
	Date        string `json:"date"`
	RuleVersion string `json:"rule_version"`
	Lang        string `json:"lang" jsonschema:"enum=en,enum=ru,enum=sr"`
	Title       string `json:"title"`
	// Value is the headline number the explanation is about.
	Value ExplanationValue `json:"value"`
	// Status is the presenter's source status, for example "calculated".
	Status string `json:"status"`
	// Blocks are rendered top to bottom. Clients must skip block types they do
	// not know and ignore unknown fields.
	Blocks []ExplanationBlock `json:"blocks"`
}

// ExplanationValue is the headline value as display text.
type ExplanationValue struct {
	Text string `json:"text"`
	Band string `json:"band,omitempty"`
}

// ExplanationBlock is one block. Only the fields of its Type are set. The
// type is an open string on purpose: clients skip types they do not know.
type ExplanationBlock struct {
	ID       string `json:"id,omitempty"`
	TabLabel string `json:"tab_label,omitempty"`
	Subtitle string `json:"subtitle,omitempty"`
	// Type is one of summary, equation, contributions, changes, facts, notes, text. Skip unknown types.
	Type  string `json:"type"`
	Title string `json:"title,omitempty"`
	// Level is the disclosure level: 1 summary, 2 factors, 3 technical
	// details. Absent on v1 responses; clients treat absent as 2.
	Level int `json:"level,omitempty" jsonschema:"enum=1,enum=2,enum=3"`
	// Action (summary blocks) is the short suggestion that goes with Text.
	Action string `json:"action,omitempty"`
	// Tone applies to a whole notes block; items may carry their own.
	Tone string `json:"tone,omitempty" jsonschema:"enum=positive,enum=negative,enum=neutral,enum=warning,enum=info"`
	// Scale (contributions) is the absolute item value that fills half of a
	// signed bar; larger values saturate.
	Scale float64 `json:"scale,omitempty"`
	// Terms is used by equation blocks.
	Terms []ExplanationTerm `json:"terms,omitempty"`
	// Items is used by contributions, changes, facts and notes blocks.
	Items []ExplanationItem `json:"items,omitempty"`
	// Text is used by text and summary blocks.
	Text string `json:"text,omitempty"`
}

// ExplanationTerm is one term of an equation chain, in display order.
type ExplanationTerm struct {
	Label  string `json:"label"`
	Text   string `json:"text"`
	Tone   string `json:"tone,omitempty" jsonschema:"enum=positive,enum=negative,enum=neutral,enum=warning,enum=info"`
	Result bool   `json:"result,omitempty"`
}

// ExplanationItem is one row of a list-like block. Text is the display
// string; Value is only the signed length of a bar and is never shown.
type ExplanationItem struct {
	Label  string   `json:"label,omitempty"`
	Text   string   `json:"text"`
	Value  *float64 `json:"value,omitempty"`
	Detail string   `json:"detail,omitempty"`
	Tone   string   `json:"tone,omitempty" jsonschema:"enum=positive,enum=negative,enum=neutral,enum=warning,enum=info"`
	// ExplanationKey, when set, names another explanation that details this
	// row (GET /api/explanations/{key}). Clients may make the row open it.
	ExplanationKey string `json:"explanation_key,omitempty"`
}

// ContractNote is published as the OpenAPI description of the operation.
const ContractNote = "Returns a list of display blocks. Block types: summary (v2, always first: text plus an optional action and a tone), equation, contributions, changes, facts, notes, text. " +
	"Each block may carry level 1, 2 or 3: 1 is the plain-language summary, 2 the factors with reader-facing names, 3 the technical detail that clients keep collapsed; an absent level means 2. " +
	"Clients MUST skip block types they do not know and MUST ignore unknown fields; new block types arrive in later versions, and the blocks that existed before summary keep their order after it. " +
	"Every number is a pre-formatted string in text; a numeric value exists only to size a bar. Clients never calculate or format numbers. " +
	"tone is one of positive, negative, neutral, warning, info and carries meaning only. All wording is localized by the server."
