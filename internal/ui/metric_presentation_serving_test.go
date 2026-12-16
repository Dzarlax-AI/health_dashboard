package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/storage"
)

// The presentation catalog is the only source of metric names, chart labels,
// colour tokens and axis hints. These tests pin what changed for clients
// (intentional display-name changes) and what must not (everything else).

var presentationLangs = []string{"en", "ru", "sr"}

// Metrics whose reader-facing name was rewritten on purpose when the names
// moved from the i18n tables into the catalog (owner-approved, plan section 3).
var intentionalNameChanges = []string{
	"active_energy", "apple_exercise_time", "blood_oxygen_saturation", "environmental_audio",
	"heart_rate", "heart_rate_variability", "readiness", "respiratory_rate", "resting_heart_rate",
	"sleep_awake", "sleep_core", "sleep_deep", "sleep_rem", "sleep_total", "sleep_unspecified",
	"vo2_max", "wrist_temperature",
}

// Old i18n keys that were never real metric ids and are not in the catalog.
// They fall back to the raw id, like every other uncatalogued metric.
var retiredNameKeys = []string{"apple_sleeping_wrist_temperature", "heart_rate_variability_sdnn", "oxygen_saturation"}

func loadOldNames(t *testing.T) map[string]map[string]string {
	t.Helper()
	raw, err := os.ReadFile("testdata/metric_names_before.json")
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]map[string]string
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	return old
}

func TestMetricPresentationDisplayNamesOnlyChangeWhereIntended(t *testing.T) {
	old := loadOldNames(t)
	changed := map[string]bool{}
	for id, byLang := range old {
		for _, lang := range presentationLangs {
			got := metricDisplayName(lang, id)
			switch {
			case slices.Contains(retiredNameKeys, id):
				if got != id {
					t.Errorf("%s/%s: retired key should fall back to its id, got %q", id, lang, got)
				}
			case got != byLang[lang]:
				changed[id] = true
				if !slices.Contains(intentionalNameChanges, id) {
					t.Errorf("%s/%s: name changed %q -> %q but is not an intentional change", id, lang, byLang[lang], got)
				}
			}
		}
	}
	for _, id := range intentionalNameChanges {
		if !changed[id] {
			t.Errorf("%s is listed as an intentional change but the name did not change", id)
		}
	}
	if got := metricDisplayName("en", "totally_unknown_metric"); got != "totally_unknown_metric" {
		t.Errorf("uncatalogued metric must keep its id, got %q", got)
	}
	// The three reader names the owner approved.
	for lang, want := range map[string]string{"en": "Time asleep", "ru": "Время сна", "sr": "Vreme sna"} {
		if got := metricDisplayName(lang, "sleep_total"); got != want {
			t.Errorf("sleep_total %s = %q, want %q", lang, got, want)
		}
	}
}

// A metric the catalog describes in depth gains optional fields; the old ones
// keep their values. Colliding names still get a variant_label.
func TestMetricPresentationCatalogItemsAreAdditive(t *testing.T) {
	metrics := []storage.MetricSummary{
		{Name: "resting_heart_rate", Units: "bpm", UnitStatus: storage.MetricUnitKnown, Count: 3, Min: "2026-01-01", Max: "2026-01-03"},
		{Name: "blood_oxygen_saturation", Units: "%", UnitStatus: storage.MetricUnitKnown, Count: 1, Min: "2026-01-01", Max: "2026-01-01"},
		{Name: "dietary_water", Units: "mL", UnitStatus: storage.MetricUnitKnown, Count: 1, Min: "2026-01-01", Max: "2026-01-01"},
		{Name: "not_in_catalog", Units: "x", UnitStatus: storage.MetricUnitUnknown, Count: 2, Min: "2026-01-01", Max: "2026-01-02"},
		{Name: "six_min_walk_distance", Units: "m", UnitStatus: storage.MetricUnitKnown, Count: 1, Min: "2026-01-01", Max: "2026-01-01"},
		{Name: "six_minute_walking_test_distance", Units: "m", UnitStatus: storage.MetricUnitKnown, Count: 1, Min: "2026-01-01", Max: "2026-01-01"},
	}
	items := buildMetricCatalogItems(metrics, "en")
	raw := make([]map[string]any, len(items))
	for i, item := range items {
		b, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &raw[i]); err != nil {
			t.Fatal(err)
		}
		if raw[i]["name"] != metrics[i].Name || raw[i]["units"] != metrics[i].Units || raw[i]["min"] != metrics[i].Min {
			t.Errorf("%s: old fields changed: %v", metrics[i].Name, raw[i])
		}
	}
	rhr := raw[0]
	for key, want := range map[string]any{
		"display_name": "Resting heart rate", "short_name": "Resting HR", "unit_label": "bpm",
		"good_direction": "lower_better", "plain": "How fast your heart beats when you are at rest.",
		"good_when": "Lower than usual is usually a good sign.",
	} {
		if rhr[key] != want {
			t.Errorf("resting_heart_rate %s = %v, want %v", key, rhr[key], want)
		}
	}
	if raw[1]["axis_min"] != 80.0 || raw[1]["axis_max"] != 100.0 {
		t.Errorf("blood oxygen axis = %v..%v", raw[1]["axis_min"], raw[1]["axis_max"])
	}
	// An explanation does not imply a preferred direction.
	if raw[2]["plain"] != "How much water you logged." || raw[2]["good_direction"] != "neutral" {
		t.Errorf("water explanation: %v", raw[2])
	}
	for _, key := range []string{"good_when", "unit_label"} {
		if _, ok := raw[2][key]; ok {
			t.Errorf("water carries %s: %v", key, raw[2][key])
		}
	}
	if raw[2]["display_name"] != "Water" || raw[2]["short_name"] != "Water" {
		t.Errorf("dietary_water: %v", raw[2])
	}
	// An uncatalogued metric keeps its id and gains nothing.
	if raw[3]["display_name"] != "not_in_catalog" || len(raw[3]) != 7 {
		t.Errorf("uncatalogued metric: %v", raw[3])
	}
	// The two walking-test series share a name and keep their variant labels.
	for _, i := range []int{4, 5} {
		if want := fmt.Sprintf(T("en", "catalog_variant_identifier"), metrics[i].Name); raw[i]["variant_label"] != want {
			t.Errorf("%s variant_label = %v, want %q", metrics[i].Name, raw[i]["variant_label"], want)
		}
	}
	if _, ok := raw[0]["variant_label"]; ok {
		t.Error("a unique name must not get a variant label")
	}
}

// What storage.MetricAxisHint served before the catalog took over. The
// catalog must reproduce it for every metric a client can ask about.
func legacyAxisHint(metric string) (lo, hi float64, ok bool) {
	key := storage.CanonicalMetricName(metric)
	if key == "blood_oxygen_saturation" {
		return 80, 100, true
	}
	if storage.CanonicalMetricUnit(key) != "%" || dbtmetrics.HealthKitLiveQuantities()[key].ArchiveScaleRequiresRevision {
		return 0, 0, false
	}
	return 0, 100, true
}

func TestMetricPresentationAxisHintsEqualWhatWasServedBefore(t *testing.T) {
	var metrics []string
	for key := range dbtmetrics.HealthKitLiveQuantities() {
		metrics = append(metrics, key)
	}
	for old, canonical := range dbtmetrics.HealthKitAliases() {
		metrics = append(metrics, old, canonical)
	}
	metrics = append(metrics, "not_a_metric", "sleep_total", "readiness")
	sort.Strings(metrics)
	withAxis := 0
	for _, metric := range metrics {
		wantLo, wantHi, wantOK := legacyAxisHint(metric)
		pl, ph := metricAxisPtrs(metric)
		if (pl != nil) != wantOK || (ph != nil) != wantOK {
			t.Errorf("%s: axis presence got %v/%v, want %v", metric, pl != nil, ph != nil, wantOK)
			continue
		}
		if wantOK {
			withAxis++
			if *pl != wantLo || *ph != wantHi {
				t.Errorf("%s: axis %v..%v, want %v..%v", metric, *pl, *ph, wantLo, wantHi)
			}
		}
	}
	if withAxis < 5 {
		t.Fatalf("only %d metrics with an axis were compared", withAxis)
	}
}

// Chart labels move to the catalog's short names; these are the only ones that
// differ from the old i18n labels.
var intentionalChartLabelChanges = map[string]bool{
	"en/sc-resp": true, "ru/sc-resp": true, "sr/sc-resp": true,
	"en/sc-spo2": true, "ru/sc-spo2": true, "sr/sc-spo2": true,
	"en/sc-vo2": true, "ru/sc-vo2": true, "sr/sc-vo2": true,
	"en/sc-cal": true, "ru/sc-cal": true, "sr/sc-cal": true,
	// Readiness is shown to readers as Recovery.
	"en/sc-ready": true, "ru/sc-ready": true, "sr/sc-ready": true,
}

func TestMetricPresentationSectionChartsKeepLegacyFields(t *testing.T) {
	raw, err := os.ReadFile("testdata/section_chart_labels_before.json")
	if err != nil {
		t.Fatal(err)
	}
	var oldLabels map[string]map[string]string
	if err := json.Unmarshal(raw, &oldLabels); err != nil {
		t.Fatal(err)
	}
	// The hex colours and chart shape are untouched by the catalog.
	legacy := map[string]SectionChart{}
	for _, meta := range sectionMeta {
		for _, c := range meta.Charts {
			legacy[c.ID] = c
		}
	}
	seen := 0
	for key := range sectionMeta {
		for _, lang := range presentationLangs {
			for _, c := range sectionCharts(key, lang) {
				seen++
				orig := legacy[c.ID]
				if c.Color != orig.Color || c.ColorDark != orig.ColorDark || c.Agg != orig.Agg || c.Unit != orig.Unit || c.Type != orig.Type || c.Metric != orig.Metric {
					t.Errorf("%s: legacy fields changed: %+v vs %+v", c.ID, c, orig)
				}
				if orig.ColorToken != "" {
					t.Errorf("%s: sectionMeta still carries a colour token", c.ID)
				}
				if want := oldLabels[lang][c.ID]; c.Label != want && !intentionalChartLabelChanges[lang+"/"+c.ID] {
					t.Errorf("%s/%s: label %q -> %q is not an intentional change", lang, c.ID, want, c.Label)
				}
			}
		}
	}
	if seen != 30 {
		t.Fatalf("compared %d charts, want 30", seen)
	}
	if got := sectionCharts("cardio", "en")[1].Label; got != "VO₂ max" {
		t.Errorf("vo2 label = %q", got)
	}
}
