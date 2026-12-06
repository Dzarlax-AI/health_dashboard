package dbtmetrics

import (
	"slices"
	"strings"
	"testing"
)

func TestValueCategoryOrdinalsSkipUnlistedValues(t *testing.T) {
	cases := []struct {
		identifier, value string
		want              float64
		ok                bool
	}{
		// Menstrual flow: none 0, light 1, medium 2, heavy 3, unspecified 1.
		{"HKCategoryTypeIdentifierMenstrualFlow", "HKCategoryValueVaginalBleedingNone", 0, true},
		{"HKCategoryTypeIdentifierMenstrualFlow", "HKCategoryValueVaginalBleedingLight", 1, true},
		{"HKCategoryTypeIdentifierMenstrualFlow", "HKCategoryValueMenstrualFlowMedium", 2, true},
		{"HKCategoryTypeIdentifierMenstrualFlow", "HKCategoryValueMenstrualFlowHeavy", 3, true},
		{"HKCategoryTypeIdentifierMenstrualFlow", "HKCategoryValueVaginalBleedingUnspecified", 1, true},
		{"HKCategoryTypeIdentifierMenstrualFlow", "5", 0, true},
		{"HKCategoryTypeIdentifierMenstrualFlow", "4", 3, true},
		{"HKCategoryTypeIdentifierMenstrualFlow", "9", 0, false},
		// Ovulation test: negative 0, estrogen surge 1, LH surge or positive 2, indeterminate skipped.
		{"HKCategoryTypeIdentifierOvulationTestResult", "HKCategoryValueOvulationTestResultNegative", 0, true},
		{"HKCategoryTypeIdentifierOvulationTestResult", "HKCategoryValueOvulationTestResultEstrogenSurge", 1, true},
		{"HKCategoryTypeIdentifierOvulationTestResult", "HKCategoryValueOvulationTestResultLuteinizingHormoneSurge", 2, true},
		{"HKCategoryTypeIdentifierOvulationTestResult", "HKCategoryValueOvulationTestResultPositive", 2, true},
		{"HKCategoryTypeIdentifierOvulationTestResult", "HKCategoryValueOvulationTestResultIndeterminate", 0, false},
		{"HKCategoryTypeIdentifierOvulationTestResult", "3", 0, false},
		{"HKCategoryTypeIdentifierOvulationTestResult", "4", 1, true},
		// Symptom severity: not present 0, mild 1, moderate 2, severe 3, unspecified 1.
		{"HKCategoryTypeIdentifierHeadache", "HKCategoryValueSeverityNotPresent", 0, true},
		{"HKCategoryTypeIdentifierHeadache", "HKCategoryValueSeverityMild", 1, true},
		{"HKCategoryTypeIdentifierHeadache", "HKCategoryValueSeverityModerate", 2, true},
		{"HKCategoryTypeIdentifierHeadache", "HKCategoryValueSeveritySevere", 3, true},
		{"HKCategoryTypeIdentifierHeadache", "HKCategoryValueSeverityUnspecified", 1, true},
		{"HKCategoryTypeIdentifierHeadache", "0", 1, true}, // raw HealthKit value: unspecified
		{"HKCategoryTypeIdentifierHeadache", "1", 0, true}, // raw HealthKit value: not present
		{"HKCategoryTypeIdentifierHeadache", "4", 3, true},
		{"HKCategoryTypeIdentifierHeadache", "5", 0, false},
		// Presence symptoms use their own enum: present 1, not present 0.
		{"HKCategoryTypeIdentifierMoodChanges", "HKCategoryValuePresencePresent", 1, true},
		{"HKCategoryTypeIdentifierMoodChanges", "HKCategoryValuePresenceNotPresent", 0, true},
		// Not value-mode and unknown types never produce an ordinal.
		{"HKCategoryTypeIdentifierMindfulSession", "0", 0, false},
		{"HKCategoryTypeIdentifierAppetiteChanges", "1", 0, false},
	}
	for _, tc := range cases {
		got, ok := ResolveHealthKitCategoryOrdinal(tc.identifier, tc.value)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s/%s = %v,%v want %v,%v", tc.identifier, tc.value, got, ok, tc.want, tc.ok)
		}
		key, _, mode := ResolveHealthKitCategory(tc.identifier, tc.value)
		if mode == "value" && (key != "") != tc.ok {
			t.Errorf("%s/%s resolved key %q but ordinal ok=%v", tc.identifier, tc.value, key, tc.ok)
		}
	}
}

func TestEveryValueCategoryHasNumericOrdinalsAndRawValues(t *testing.T) {
	seen := 0
	for identifier, row := range healthKit.Categories {
		if row.Mode != "value" {
			continue
		}
		seen++
		if row.LiveGrain != "event_start" || row.Unit != "ordinal" {
			t.Errorf("%s: unit %q grain %q", identifier, row.Unit, row.LiveGrain)
		}
		raw := 0
		for value := range row.Values {
			if _, ok := ResolveHealthKitCategoryOrdinal(identifier, value); !ok {
				t.Errorf("%s/%s has a non-numeric ordinal", identifier, value)
			}
			if value != "" && strings.Trim(value, "0123456789") == "" {
				raw++
			}
		}
		if raw == 0 {
			t.Errorf("%s lists no raw HealthKit values for the iOS app", identifier)
		}
		if !strings.HasPrefix(row.Key, "symptom_") && !slices.Contains([]string{"menstrual_flow", "ovulation_test_result"}, row.Key) {
			t.Errorf("unexpected value category key %q", row.Key)
		}
	}
	if seen < 40 {
		t.Fatalf("only %d value categories", seen)
	}
}

func TestMenstrualCycleStartIsDerivedFromMetadata(t *testing.T) {
	key, unit, metadataKey, ok := HealthKitCycleStart("HKCategoryTypeIdentifierMenstrualFlow")
	if !ok || key != "menstrual_cycle_start" || unit != "count" || metadataKey != "HKMenstrualCycleStart" {
		t.Fatalf("cycle start = %q %q %q %v", key, unit, metadataKey, ok)
	}
	if _, _, _, ok := HealthKitCycleStart("HKCategoryTypeIdentifierHeadache"); ok {
		t.Fatal("only menstrual flow derives a cycle start")
	}
	live := HealthKitLiveQuantities()
	for key, unit := range map[string]string{"menstrual_cycle_start": "count", "menstrual_flow": "ordinal"} {
		if row := live[key]; row.Unit != unit || row.LiveGrain != "event_start" {
			t.Errorf("%s live definition = %+v", key, row)
		}
	}
	if HealthKitFallbackKeyAllowed("menstrual_cycle_start") || HealthKitFallbackKeyAllowed("mood_valence") {
		t.Fatal("derived keys must not be reachable through the XML fallback key route")
	}
}

func TestStateOfMindAndNewQuantitiesAreLiveKeys(t *testing.T) {
	live := HealthKitLiveQuantities()
	want := map[string][2]string{
		"mood_valence":                   {"valence", "sample_start"},
		"mood_valence_daily":             {"valence", "sample_start"},
		"breathing_disturbances":         {"count/hr", "sample_start"},
		"workout_effort_score":           {"appleEffortScore", "sample_start"},
		"estimated_workout_effort_score": {"appleEffortScore", "sample_start"},
		"basal_body_temperature":         {"degC", "sample_start"},
		"intermenstrual_bleeding":        {"count", "event_start"},
		"symptom_fatigue":                {"ordinal", "event_start"},
	}
	for key, w := range want {
		if got := live[key]; got.Unit != w[0] || got.LiveGrain != w[1] {
			t.Errorf("%s = %+v want %v", key, got, w)
		}
	}
	// Established category counters keep sending no grain.
	if _, ok := live["high_heart_rate_event"]; ok {
		t.Fatal("established event counters must stay unknown to the v2 grain contract")
	}
}
