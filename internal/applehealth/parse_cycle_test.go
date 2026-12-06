package applehealth

import (
	"math"
	"strings"
	"testing"

	"health-receiver/internal/storage"
)

const cycleFixture = `<HealthData locale="en_US">
 <Record type="HKCategoryTypeIdentifierMenstrualFlow" sourceName="Cycle App" value="HKCategoryValueVaginalBleedingMedium" startDate="2026-02-01 08:00:00 +0100" endDate="2026-02-01 08:00:00 +0100">
  <MetadataEntry key="HKMenstrualCycleStart" value="1"/>
 </Record>
 <Record type="HKCategoryTypeIdentifierMenstrualFlow" sourceName="Cycle App" value="HKCategoryValueMenstrualFlowLight" startDate="2026-02-02 08:00:00 +0100" endDate="2026-02-02 08:00:00 +0100"/>
 <Record type="HKCategoryTypeIdentifierMenstrualFlow" sourceName="Cycle App" value="HKCategoryValueVaginalBleedingNone" startDate="2026-02-03 08:00:00 +0100" endDate="2026-02-03 08:00:00 +0100">
  <MetadataEntry key="HKMenstrualCycleStart" value="0"/>
 </Record>
 <Record type="HKCategoryTypeIdentifierHeadache" sourceName="Health" value="HKCategoryValueSeverityModerate" startDate="2026-02-04 09:00:00 +0100" endDate="2026-02-04 10:00:00 +0100"/>
 <Record type="HKCategoryTypeIdentifierHeadache" sourceName="Health" value="HKCategoryValueSeverityNotPresent" startDate="2026-02-05 09:00:00 +0100" endDate="2026-02-05 10:00:00 +0100"/>
 <Record type="HKCategoryTypeIdentifierOvulationTestResult" sourceName="Test App" value="HKCategoryValueOvulationTestResultLuteinizingHormoneSurge" startDate="2026-02-06 07:00:00 +0100" endDate="2026-02-06 07:00:00 +0100"/>
 <Record type="HKCategoryTypeIdentifierOvulationTestResult" sourceName="Test App" value="HKCategoryValueOvulationTestResultIndeterminate" startDate="2026-02-07 07:00:00 +0100" endDate="2026-02-07 07:00:00 +0100"/>
 <Record type="HKCategoryTypeIdentifierIntermenstrualBleeding" sourceName="Cycle App" value="HKCategoryValueNotApplicable" startDate="2026-02-08 07:00:00 +0100" endDate="2026-02-08 07:00:00 +0100"/>
 <Record type="HKQuantityTypeIdentifierBasalBodyTemperature" sourceName="Thermometer" unit="degC" value="36.5" startDate="2026-02-09 06:30:00 +0100" endDate="2026-02-09 06:30:00 +0100"/>
 <Record type="HKQuantityTypeIdentifierBasalBodyTemperature" sourceName="Thermometer" unit="degF" value="97.7" startDate="2026-02-10 06:30:00 +0100" endDate="2026-02-10 06:30:00 +0100"/>
 <Record type="HKQuantityTypeIdentifierAppleSleepingBreathingDisturbances" sourceName="Watch" unit="count/hr" value="2" startDate="2026-02-11 06:30:00 +0100" endDate="2026-02-11 06:30:00 +0100"/>
 <Record type="HKQuantityTypeIdentifierWorkoutEffortScore" sourceName="Watch" unit="appleEffortScore" value="7" startDate="2026-02-11 18:00:00 +0100" endDate="2026-02-11 18:00:00 +0100"/>
 <Record type="HKCategoryTypeIdentifierAppetiteChanges" sourceName="Health" value="HKCategoryValueAppetiteChangesIncreased" startDate="2026-02-12 09:00:00 +0100" endDate="2026-02-12 10:00:00 +0100"/>
</HealthData>`

func TestXMLMapsCycleSymptomAndOvulationRecords(t *testing.T) {
	var points []storage.MetricPoint
	err := ParseXMLWithOptions(strings.NewReader(cycleFixture), EmitOptions{
		Points: func(batch []storage.MetricPoint) { points = append(points, batch...) },
	})
	if err != nil {
		t.Fatal(err)
	}
	assertPoint(t, points, "menstrual_flow", "ordinal", "2026-02-01 08:00:00 +0100", "Cycle App", 2)
	assertPoint(t, points, "menstrual_flow", "ordinal", "2026-02-02 08:00:00 +0100", "Cycle App", 1)
	assertPoint(t, points, "menstrual_flow", "ordinal", "2026-02-03 08:00:00 +0100", "Cycle App", 0)
	assertPoint(t, points, "menstrual_cycle_start", "count", "2026-02-01 08:00:00 +0100", "Cycle App", 1)
	assertMetricCount(t, points, "menstrual_cycle_start", 1)
	assertMetricCount(t, points, "menstrual_flow", 3)

	assertPoint(t, points, "symptom_headache", "ordinal", "2026-02-04 09:00:00 +0100", "Health", 2)
	assertPoint(t, points, "symptom_headache", "ordinal", "2026-02-05 09:00:00 +0100", "Health", 0)

	assertPoint(t, points, "ovulation_test_result", "ordinal", "2026-02-06 07:00:00 +0100", "Test App", 2)
	assertMetricCount(t, points, "ovulation_test_result", 1) // indeterminate is not sent

	assertPoint(t, points, "intermenstrual_bleeding", "count", "2026-02-08 07:00:00 +0100", "Cycle App", 1)
	assertPoint(t, points, "basal_body_temperature", "degC", "2026-02-09 06:30:00 +0100", "Thermometer", 36.5)
	// 97.7 degF is converted before the range check: 36.5 degC.
	assertMetricCount(t, points, "basal_body_temperature", 2)
	for _, p := range points {
		if p.MetricName == "basal_body_temperature" && p.Date == "2026-02-10 06:30:00 +0100" &&
			(p.Units != "degC" || math.Abs(p.Qty-36.5) > 1e-9) {
			t.Fatalf("degF reading = %+v", p)
		}
	}
	if got := parseRecord(map[string]string{"type": "HKQuantityTypeIdentifierBasalBodyTemperature", "unit": "degF",
		"value": "50", "startDate": "2026-02-10 06:30:00 +0100", "sourceName": "T"}); len(got) != 0 {
		t.Fatalf("an impossible converted reading was kept: %+v", got)
	}
	assertPoint(t, points, "breathing_disturbances", "count/hr", "2026-02-11 06:30:00 +0100", "Watch", 2)
	assertPoint(t, points, "workout_effort_score", "appleEffortScore", "2026-02-11 18:00:00 +0100", "Watch", 7)
	// Appetite changes use a different enum and are not mapped as severity.
	for _, p := range points {
		if strings.Contains(p.MetricName, "appetite") {
			t.Fatalf("appetite changes were mapped: %+v", p)
		}
	}
}

func TestParseRecordWithoutMetadataNeverStartsACycle(t *testing.T) {
	points := parseRecord(map[string]string{
		"type": "HKCategoryTypeIdentifierMenstrualFlow", "value": "HKCategoryValueVaginalBleedingHeavy",
		"startDate": "2026-02-01 08:00:00 +0100", "sourceName": "Cycle App",
	})
	if len(points) != 1 || points[0].MetricName != "menstrual_flow" || points[0].Qty != 3 {
		t.Fatalf("points = %+v", points)
	}
}
