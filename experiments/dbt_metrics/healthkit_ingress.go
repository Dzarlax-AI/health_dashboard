package dbtmetrics

import (
	_ "embed"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
)

//go:embed models/health_metric_catalog.yml
var metricCatalog []byte

type HealthKitQuantity struct {
	Key                          string   `json:"key"`
	Unit                         string   `json:"unit"`
	LiveGrain                    string   `json:"live_grain"`
	XMLDefaultUnit               string   `json:"xml_default_unit"`
	XMLLegacyKey                 string   `json:"xml_legacy_key"`
	XMLRequiresUnit              bool     `json:"xml_requires_unit"`
	XMLFraction                  bool     `json:"xml_fraction_to_percent"`
	XMLFahrenheitToCelsius       bool     `json:"xml_fahrenheit_to_celsius"`
	LegacyIDs                    []string `json:"legacy_identifiers"`
	SeparateArchiveSamples       bool     `json:"separate_archive_samples"`
	ArchiveScaleRequiresRevision bool     `json:"archive_scale_requires_revision"`
}

// healthKitCategory describes one HealthKit category type. Modes:
//   - sleep_stages, stand_hour, duration_minutes: special handling by the importers.
//   - count: every sample whose value is listed in Values is one event (qty 1).
//   - value: qty is the ordinal that Values assigns to the sample value. A value
//     absent from Values is skipped, never sent as a default. CycleStartKey adds a
//     second event metric (qty 1) for samples whose CycleStartMetadataKey metadata
//     entry is true.
//
// LiveGrain is set only for keys the v2 payload contract validates.
type healthKitCategory struct {
	Key                   string            `json:"key"`
	Unit                  string            `json:"unit"`
	Mode                  string            `json:"mode"`
	LiveGrain             string            `json:"live_grain"`
	Values                map[string]string `json:"values"`
	CycleStartKey         string            `json:"cycle_start_key"`
	CycleStartMetadataKey string            `json:"cycle_start_metadata_key"`
}

// healthKitStateOfMind describes a metric derived from HKStateOfMind valence.
type healthKitStateOfMind struct {
	Unit      string `json:"unit"`
	Kind      string `json:"kind"`
	LiveGrain string `json:"live_grain"`
}

type HealthKitUnitRule struct {
	Unit       string  `json:"unit"`
	Divisor    float64 `json:"divisor"`
	Multiplier float64 `json:"multiplier"`
}

type healthKitSpec struct {
	observationKeys map[string]json.RawMessage
	Version         int                                     `json:"version"`
	Quantities      map[string]HealthKitQuantity            `json:"quantities"`
	Categories      map[string]healthKitCategory            `json:"categories"`
	StateOfMind     map[string]healthKitStateOfMind         `json:"state_of_mind"`
	Aliases         map[string]string                       `json:"aliases"`
	UnitRules       map[string]map[string]HealthKitUnitRule `json:"unit_rules"`
}

var healthKit = loadHealthKitSpec()
var healthKitReservedKeys = reservedHealthKitKeys()

func reservedHealthKitKeys() map[string]bool {
	result := make(map[string]bool, len(healthKit.observationKeys))
	for key := range healthKit.observationKeys {
		result[key] = true
	}
	for legacy, canonical := range healthKit.Aliases {
		result[legacy], result[canonical] = true, true
	}
	for _, row := range healthKit.Quantities {
		result[row.Key] = true
	}
	for key := range healthKit.StateOfMind {
		result[key] = true
	}
	for _, row := range healthKit.Categories {
		result[row.Key] = true
		if row.CycleStartKey != "" {
			result[row.CycleStartKey] = true
		}
		if row.Mode == "sleep_stages" {
			for _, key := range row.Values {
				result[key] = true
			}
		}
	}
	return result
}

func loadHealthKitSpec() healthKitSpec {
	var document struct {
		Models []struct {
			Name   string
			Config struct {
				Meta struct {
					Catalog struct {
						Ingress      healthKitSpec              `json:"healthkit_ingress"`
						Observations map[string]json.RawMessage `json:"observations"`
					} `json:"health_catalog"`
				}
			}
		}
	}
	if err := json.Unmarshal(metricCatalog, &document); err != nil {
		panic("invalid embedded HealthKit catalog: " + err.Error())
	}
	for _, model := range document.Models {
		if model.Name != "semantic_metric_catalog_v1" {
			continue
		}
		spec := model.Config.Meta.Catalog.Ingress
		spec.observationKeys = model.Config.Meta.Catalog.Observations
		if spec.Version != 1 || len(spec.Quantities) == 0 || len(spec.Categories) == 0 {
			break
		}
		for _, id := range slices.Sorted(maps.Keys(spec.Quantities)) {
			row := spec.Quantities[id]
			for _, legacy := range row.LegacyIDs {
				if _, exists := spec.Quantities[legacy]; exists {
					panic("duplicate HealthKit identifier: " + legacy)
				}
				spec.Quantities[legacy] = row
			}
		}
		return spec
	}
	panic("missing embedded HealthKit ingress catalog version 1")
}

// ResolveHealthKitQuantity matches the complete HealthKit type identifier.
func ResolveHealthKitQuantity(identifier string) (HealthKitQuantity, bool) {
	row, ok := healthKit.Quantities[identifier]
	return row, ok
}

// ResolveHealthKitCategory uses the category value only for value-specific types.
func ResolveHealthKitCategory(identifier, value string) (key, unit, mode string) {
	row := healthKit.Categories[identifier]
	if row.Mode == "sleep_stages" {
		return row.Values[value], row.Unit, row.Mode
	}
	if row.Mode == "count" || row.Mode == "value" {
		if _, allowed := row.Values[value]; !allowed {
			return "", row.Unit, row.Mode
		}
	}
	return row.Key, row.Unit, row.Mode
}

// ResolveHealthKitCategoryOrdinal returns the ordinal a value-mode category
// assigns to a sample value (an enum name from XML or its raw integer). Values
// the catalog does not list, such as an indeterminate ovulation test, are
// skipped.
func ResolveHealthKitCategoryOrdinal(identifier, value string) (float64, bool) {
	row := healthKit.Categories[identifier]
	if row.Mode != "value" {
		return 0, false
	}
	text, ok := row.Values[value]
	if !ok {
		return 0, false
	}
	ordinal, err := strconv.ParseFloat(text, 64)
	return ordinal, err == nil
}

// HealthKitCycleStart reports the derived cycle-start event of a category: its
// metric key, unit and the metadata entry whose true value marks a sample.
func HealthKitCycleStart(identifier string) (key, unit, metadataKey string, ok bool) {
	row := healthKit.Categories[identifier]
	if row.CycleStartKey == "" {
		return "", "", "", false
	}
	return row.CycleStartKey, "count", row.CycleStartMetadataKey, true
}

func HealthKitFallbackKeyAllowed(key string) bool {
	return key != "" && !healthKitReservedKeys[key]
}

func CanonicalHealthKitKey(key string) string {
	if canonical, ok := healthKit.Aliases[key]; ok {
		return canonical
	}
	return key
}

func ResolveHealthKitUnit(key, unit string) (HealthKitUnitRule, bool) {
	rule, ok := healthKit.UnitRules[key][unit]
	return rule, ok
}

func HealthKitAliases() map[string]string {
	return maps.Clone(healthKit.Aliases)
}

func HealthKitUnitRules() map[string]map[string]HealthKitUnitRule {
	result := make(map[string]map[string]HealthKitUnitRule, len(healthKit.UnitRules))
	for metric, rules := range healthKit.UnitRules {
		result[metric] = maps.Clone(rules)
	}
	return result
}

// HealthKitLiveQuantities returns definitions indexed by the canonical wire key.
//
// Quantities are the HealthKit quantity types. Value and count categories with
// a declared live grain, their derived cycle-start event, and State of Mind
// valences are included under the same definition type so the v2 contract
// validates their unit and grain like any other live key. Categories without
// live_grain (the established event counters) stay unknown keys.
func HealthKitLiveQuantities() map[string]HealthKitQuantity {
	result := make(map[string]HealthKitQuantity)
	for _, row := range healthKit.Quantities {
		if row.LiveGrain != "" {
			result[row.Key] = row
		}
	}
	for _, row := range healthKit.Categories {
		if row.LiveGrain == "" {
			continue
		}
		result[row.Key] = HealthKitQuantity{Key: row.Key, Unit: row.Unit, LiveGrain: row.LiveGrain}
		if row.CycleStartKey != "" {
			result[row.CycleStartKey] = HealthKitQuantity{Key: row.CycleStartKey, Unit: "count", LiveGrain: row.LiveGrain}
		}
	}
	for key, row := range healthKit.StateOfMind {
		result[key] = HealthKitQuantity{Key: key, Unit: row.Unit, LiveGrain: row.LiveGrain}
	}
	return result
}

// HealthKitZeroOrSignedKeys lists live keys whose zero or negative values are
// real observations: ordinals (0 is "not present", "none", "negative") and
// valences (-1..1). The hourly and daily caches keep only qty > 0, so readers
// serve these keys straight from metric_points.
func HealthKitZeroOrSignedKeys() []string {
	var keys []string
	for key, row := range HealthKitLiveQuantities() {
		if row.Unit == "ordinal" || row.Unit == "valence" {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// HealthKitDerivedKeys returns parallel slices: each base key and the metric an
// importer derives from its samples (menstrual_flow -> menstrual_cycle_start).
// A newer snapshot that covers the base key also covers its derived key, so a
// corrected sample can remove the stale derived event.
func HealthKitDerivedKeys() (base, derived []string) {
	for _, id := range slices.Sorted(maps.Keys(healthKit.Categories)) {
		if row := healthKit.Categories[id]; row.CycleStartKey != "" {
			base, derived = append(base, row.Key), append(derived, row.CycleStartKey)
		}
	}
	return base, derived
}
