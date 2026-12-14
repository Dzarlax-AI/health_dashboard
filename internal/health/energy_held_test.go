package health

import "testing"

func TestEnergyHeldCalendarBoundary(t *testing.T) {
	ls := GetStrings("en")
	for _, tc := range []struct {
		value, date string
		expired     bool
	}{
		{"2026-03-27", "2026-03-29", false},
		{"2026-03-27", "2026-03-30", true},
		{"2026-10-23", "2026-10-25", false},
		{"2026-10-23", "2026-10-26", true},
		{"", "2026-03-30", true},
		{"2026-03-31", "2026-03-30", true},
	} {
		bank := &EnergyBank{Flags: []string{"missing_sleep_input"}, ActionVerdict: "moderate", ValueDate: tc.value}
		bank.ExpireHeldVerdict(tc.date, ls)
		if (bank.ActionVerdict == InsufficientData) != tc.expired {
			t.Fatalf("%+v: %s", tc, bank.ActionVerdict)
		}
	}
	current := &EnergyBank{Flags: []string{"activity_pending"}, ActionVerdict: "moderate"}
	current.ExpireHeldVerdict("2026-03-30", ls)
	if current.ActionVerdict != "moderate" {
		t.Fatal("lost fresh morning verdict")
	}
}

func TestEnergyHeldNoActionOrPromotion(t *testing.T) {
	ls := GetStrings("en")
	b := &BriefingResponse{EnergyBank: &EnergyBank{ActionVerdict: InsufficientData}, ReadinessToday: 40, ReadinessServing: &ReadinessServingState{Status: ReadinessServingFresh, Confidence: ReadinessConfidenceFinal}, IllnessSuspicion: &IllnessSuspicion{Confidence: IllnessConfidenceModerate}}
	if got := b.GuidanceBasis(ls); got.ActionVerdict != "rest" {
		t.Fatalf("promoted rest: %+v", got)
	}
	b.IllnessSuspicion = nil
	b.ReadinessCapReason = ReadinessStatusNoComponents
	if b.GuidanceBasis(ls) != nil {
		t.Fatal("neutral score generated advice")
	}
	primary := choosePrimaryInsight(b, &DailyDecision{Mode: InsufficientData, Label: "Missing", Reason: "Gap"}, make([]DailyInsightDomain, 2), insightCopy{})
	if primary.NextStep != nil || primary.State != InsufficientData {
		t.Fatalf("%+v", primary)
	}
}
