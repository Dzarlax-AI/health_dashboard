// Package explain turns already-computed Health values into a small, fixed,
// client-agnostic explanation view-model.
//
// Contract rules (also published in the OpenAPI description):
//   - A response is a list of blocks. v1 defines exactly six block types:
//     equation, contributions, changes, facts, notes, text.
//   - Clients MUST skip block types they do not know and MUST ignore unknown
//     fields. New block types are added in later contract versions; presenters
//     therefore put v1 blocks first.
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
	// Type is one of equation, contributions, changes, facts, notes, text. Skip unknown types.
	Type  string `json:"type"`
	Title string `json:"title,omitempty"`
	// Tone applies to a whole notes block; items may carry their own.
	Tone string `json:"tone,omitempty" jsonschema:"enum=positive,enum=negative,enum=neutral,enum=warning,enum=info"`
	// Scale (contributions) is the absolute item value that fills half of a
	// signed bar; larger values saturate.
	Scale float64 `json:"scale,omitempty"`
	// Terms is used by equation blocks.
	Terms []ExplanationTerm `json:"terms,omitempty"`
	// Items is used by contributions, changes, facts and notes blocks.
	Items []ExplanationItem `json:"items,omitempty"`
	// Text is used by text blocks.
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
}

// ContractNote is published as the OpenAPI description of the operation.
const ContractNote = "Returns a list of display blocks. v1 block types: equation, contributions, changes, facts, notes, text. " +
	"Clients MUST skip block types they do not know and MUST ignore unknown fields; new block types arrive in later versions. " +
	"Every number is a pre-formatted string in text; a numeric value exists only to size a bar. Clients never calculate or format numbers. " +
	"tone is one of positive, negative, neutral, warning, info and carries meaning only. All wording is localized by the server."
