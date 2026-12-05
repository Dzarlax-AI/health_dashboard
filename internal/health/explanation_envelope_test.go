package health

import (
	"encoding/json"
	"testing"
	"time"
)

func intPtr(v int) *int { return &v }

func sleepComparisons() map[string]SleepDurationComparison {
	observed := time.Date(2026, 11, 20, 7, 0, 0, 0, time.UTC)
	base := NewSleepDurationComparison(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC))
	available := base
	available.Status = SleepComparisonAvailable
	available.DurationMinutes, available.ReferenceMinutes, available.EligibleNights, available.DeltaMinutes = intPtr(420), intPtr(420), intPtr(12), intPtr(0)
	available.Source, available.PreferredSleepSource, available.SourceSelectionReason = "watch", "watch", "preferred"
	available.Capture, available.Assessment, available.Finalization = "complete", "plausible", "final"
	available.ObservedAt, available.FactVersion = &observed, "v1"
	noNight := base
	noNight.Status = SleepComparisonNoNight
	ineligible := base
	ineligible.Status = SleepComparisonIneligible
	ineligible.DurationMinutes = intPtr(90)
	insufficient := base
	insufficient.Status = SleepComparisonInsufficient
	insufficient.DurationMinutes, insufficient.EligibleNights = intPtr(400), intPtr(3)
	unavailable := base // DeltaMinutes nil
	return map[string]SleepDurationComparison{
		"available": available, "no_night": noNight, "ineligible_night": ineligible,
		"insufficient_history": insufficient, "unavailable": unavailable,
	}
}

func TestSleepDurationEnvelopeRoundTripAllStatuses(t *testing.T) {
	for name, c := range sleepComparisons() {
		t.Run(name, func(t *testing.T) {
			env := c.Envelope()
			if env.Kind != ExplanationKindSleepDuration || env.RuleVersion != SleepComparisonRuleVersion || env.Date != c.WakeDate {
				t.Fatalf("header: %+v", env)
			}
			back, err := env.SleepDurationComparison()
			if err != nil {
				t.Fatal(err)
			}
			want, _ := json.Marshal(c)
			got, _ := json.Marshal(back)
			if string(want) != string(got) {
				t.Fatalf("round trip differs\n%s\n%s", want, got)
			}
			if (c.Status == SleepComparisonAvailable) != (len(env.Limitations) == 0) {
				t.Fatalf("limitations: %+v", env.Limitations)
			}
		})
	}
}

func TestSleepDurationEnvelopeNilDeltaDiffersFromZero(t *testing.T) {
	cs := sleepComparisons()
	unavailable, available := cs["unavailable"].Envelope(), cs["available"]
	available.Status = SleepComparisonUnavailable
	zero := available.Envelope()
	if unavailable.SleepDuration.DeltaMinutes != nil || zero.SleepDuration.DeltaMinutes == nil || *zero.SleepDuration.DeltaMinutes != 0 {
		t.Fatal("nil delta and zero delta must stay distinct")
	}
	for _, env := range []ExplanationEnvelope{unavailable, zero} {
		back, err := env.SleepDurationComparison()
		if err != nil {
			t.Fatal(err)
		}
		if (back.DeltaMinutes == nil) != (env.SleepDuration.DeltaMinutes == nil) {
			t.Fatal("delta nil-ness lost")
		}
	}
}

func TestEnvelopeRequiresExactlyOneMatchingVariant(t *testing.T) {
	c := sleepComparisons()["available"]
	env := c.Envelope()
	env.Readiness = &ReadinessExplanation{}
	if _, err := env.SleepDurationComparison(); err == nil {
		t.Fatal("two variants must be rejected")
	}
	if _, err := (ExplanationEnvelope{Kind: ExplanationKindSleepDuration}).SleepDurationComparison(); err == nil {
		t.Fatal("no variant must be rejected")
	}
	_, g1 := readExplanationFixture(t, "g1")
	re := g1.Envelope()
	if re.RuleVersion != "readiness_score:3" || re.Readiness == nil || re.SleepDuration != nil {
		t.Fatalf("%+v", re)
	}
	if _, err := re.SleepDurationComparison(); err == nil {
		t.Fatal("readiness envelope must not convert to sleep")
	}
}

func TestSleepDurationComparisonJSONSnapshotUnchanged(t *testing.T) {
	c := sleepComparisons()["available"]
	got, _ := json.Marshal(c)
	const want = `{"wake_date":"2026-11-20","status":"available","duration_minutes":420,"source":"watch","preferred_sleep_source":"watch","source_selection_reason":"preferred","capture":"complete","assessment":"plausible","finalization":"final","window_start":"2026-10-21","window_end_exclusive":"2026-11-20","eligible_nights":12,"reference_minutes":420,"delta_minutes":0,"rule_version":"sleep_duration_reference_v1","observed_at":"2026-11-20T07:00:00Z","fact_version":"v1"}`
	if string(got) != want {
		t.Fatalf("sleep comparison JSON changed:\n%s", got)
	}
}
