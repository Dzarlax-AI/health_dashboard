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

// PresentationCatalog is the parsed catalog.
type PresentationCatalog struct {
	SchemaVersion int                          `yaml:"schema_version"`
	Phrases       map[string]Localized         `yaml:"phrases"`
	Actions       map[string]Localized         `yaml:"actions"`
	Entries       map[string]PresentationEntry `yaml:"entries"`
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
