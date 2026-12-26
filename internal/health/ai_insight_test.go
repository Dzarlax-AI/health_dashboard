package health

import (
	"encoding/json"
	"strings"
	"testing"
)

func aiInsightTestSnapshot() *DailyInsightSnapshot {
	return &DailyInsightSnapshot{
		Date: "2026-09-24",
		Primary: DailyInsight{State: "insight", Observation: "A measured day is reasonable.", Meaning: "Recovery is mixed.",
			NextStep: &DailyInsightAction{ID: "moderate", Text: "Keep activity light."}},
		Domains: []DailyInsightDomain{{Key: "sleep", DataState: "fresh", Summary: "Sleep was shorter than usual.",
			Insight: DailyInsight{State: "insight", Observation: "Sleep was short.", Meaning: "This is one signal."}},
			{Key: "recovery", DataState: "stale", Insight: DailyInsight{State: "insight", Observation: "Old recovery signal."}}},
		NarrativeFacts: []DailyInsightNarrativeFact{{ID: "sleep-short", Domain: "sleep", Statement: "Sleep was shorter than usual.", Fresh: true,
			EvidenceIDs: []string{"sleep-evidence"}, DisplayValues: []string{"6.5"}},
			{ID: "recovery-old", Domain: "recovery", Statement: "Old recovery signal.", Fresh: false,
				EvidenceIDs: []string{"recovery-evidence"}}},
	}
}

func TestAIInsightInputSeparatesDomainsAndBindsOverallSiblings(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	sleep, ok := BuildAIInsightInput(snapshot, "en", "sleep", nil)
	if !ok || len(sleep.Facts) != 1 || sleep.Facts[0].ID != "sleep-short" || sleep.ServerInsight.State != "insight" || sleep.ServerInsight.Observation != "" {
		t.Fatalf("sleep input = %#v eligible=%v", sleep, ok)
	}
	if _, ok := BuildAIInsightInput(snapshot, "en", "recovery", nil); ok {
		t.Fatal("stale recovery became eligible")
	}
	overall, ok := BuildAIInsightInput(snapshot, "en", "overall", []AIInsightSibling{{Slot: "sleep", State: "ready", Text: "A quiet day still has room for a walk."}})
	if !ok || len(overall.Facts) != 1 || len(overall.Siblings) != 1 {
		t.Fatalf("overall input = %#v eligible=%v", overall, ok)
	}
	changed := overall
	changed.Siblings = []AIInsightSibling{{Slot: "sleep", State: "ready", Text: "Different reading."}}
	if AIInsightInputHash(overall) == AIInsightInputHash(changed) {
		t.Fatal("overall hash ignored a changed sibling opinion")
	}
}

// The AI writes its own explanation from the facts. It must not see the
// server's sentences, so it cannot echo or argue with them.
func TestAIInsightInputOmitsServerProse(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	snapshot.Primary.NextStep.ID = "daily-decision-moderate"
	input, eligible := BuildAIInsightInput(snapshot, "en", "sleep", nil)
	if !eligible || input.ServerInsight.State != "insight" {
		t.Fatalf("missing structural server state: %#v", input)
	}
	for _, view := range []AIInsightServerView{input.ServerInsight, input.DailyGuidance} {
		if view.Observation != "" || view.Meaning != "" || view.Action != "" {
			t.Fatalf("server prose reached the AI input: %#v", view)
		}
	}
	if input.DailyGuidance.ActionMode != "moderate" {
		t.Fatalf("daily guidance action mode = %q, want moderate", input.DailyGuidance.ActionMode)
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, prose := range []string{"Sleep was short.", "This is one signal.", "A measured day is reasonable.", "Recovery is mixed.", "Keep activity light.", `"visible_copy"`} {
		if strings.Contains(string(encoded), prose) {
			t.Fatalf("server prose %q remains in packet: %s", prose, encoded)
		}
	}
}

func TestAIInsightInputDeduplicatesRecoveryHeadlineWhenComponentHasSameMetric(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	snapshot.Domains[1].DataState = "fresh"
	snapshot.NarrativeFacts = []DailyInsightNarrativeFact{
		{ID: "readiness_hrv_current", Domain: "recovery", Fresh: true, Statement: "HRV 54 ms versus 49 ms personal baseline.", DisplayValues: []string{"54", "49"}, EvidenceIDs: []string{"component"}},
		{ID: "headline_heart_rate_variability", Domain: "recovery", Fresh: true, Statement: "HRV 54 ms versus 49 ms personal baseline.", DisplayValues: []string{"54", "49"}, EvidenceIDs: []string{"headline"}},
		{ID: "readiness_rhr_current", Domain: "recovery", Fresh: true, Statement: "Resting heart rate 51 bpm today.", DisplayValues: []string{"51"}, EvidenceIDs: []string{"rhr"}},
	}
	input, eligible := BuildAIInsightInput(snapshot, "en", "recovery", nil)
	if !eligible || len(input.Facts) != 2 || input.Facts[0].ID != "readiness_hrv_current" || input.Facts[1].ID != "readiness_rhr_current" {
		t.Fatalf("duplicate headline reached Luna: %#v eligible=%v", input.Facts, eligible)
	}
}

func TestAIInsightEnergyFactContainsMeasurementsNotRepeatedServerVerdict(t *testing.T) {
	snapshot := BuildDailyInsightSnapshot(&BriefingResponse{Date: "2026-09-26", EnergyBank: &EnergyBank{
		Current: 42, Capacity: 90, MorningLevel: intPtr(90), DrainSoFar: 8, Strain: 3, Stress: 2,
		ActionVerdict: "moderate", VerdictLabel: "Moderate day", VerdictReason: "Unique server conclusion.",
	}}, "en")
	if snapshot == nil {
		t.Fatal("missing snapshot")
	}
	for _, fact := range snapshot.NarrativeFacts {
		if fact.ID != "energy_authoritative_state" {
			continue
		}
		if !strings.Contains(fact.Statement, "42") || !strings.Contains(fact.Statement, "90") || strings.Contains(fact.Statement, "Unique server conclusion") || strings.Contains(fact.Statement, "Moderate day") || strings.Contains(fact.Meaning, "non-comparable") {
			t.Fatalf("energy fact duplicates server interpretation: %#v", fact)
		}
		return
	}
	t.Fatal("missing Energy measurements fact")
}

func TestAIInsightOverallCanUseFreshFactsWhenServerPrimaryHasDataGap(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	snapshot.Primary.State = "insufficient_data"
	snapshot.Primary.AnswerKind = DailyInsightAnswerDataGuidance
	snapshot.Primary.GapReason = "recovery_data_accruing"
	snapshot.Primary.Remediation = "sync_recovery"
	input, eligible := BuildAIInsightInput(snapshot, "en", "overall", nil)
	if !eligible || input.ServerInsight.State != "insufficient_data" || input.ServerInsight.GapReason != "recovery_data_accruing" || len(input.Facts) != 1 || len(input.DomainStates) != 2 || input.DomainStates[1].DataState != "stale" {
		t.Fatalf("overall input = %#v eligible=%v", input, eligible)
	}
	snapshot.NarrativeFacts[0].Fresh = false
	if _, eligible := BuildAIInsightInput(snapshot, "en", "overall", nil); eligible {
		t.Fatal("overall without fresh facts became eligible")
	}
}

func TestAIInsightPartialSleepNeedsExplicitlySafeFacts(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	snapshot.Domains[0].DataState = "partial"
	snapshot.Domains[0].Insight.State = "insufficient_data"
	snapshot.Domains[0].Insight.GapReason = "sleep_partial"
	snapshot.NarrativeFacts = []DailyInsightNarrativeFact{
		{ID: "sleep_canonical_comparison", Domain: "sleep", Fresh: true, Statement: "Canonical sleep duration: 1.0 h against a recent average of 5.9 h.", DisplayValues: []string{"1.0", "5.9"}, EvidenceIDs: []string{"sleep-current"}},
		{ID: "sleep_recent_four_day_pattern", Domain: "sleep", Fresh: true, Statement: "The newest two-day average is 4.7 h.", DisplayValues: []string{"4.7"}, EvidenceIDs: []string{"sleep-pattern"}},
		{ID: "energy_authoritative_state", Domain: "energy", Fresh: true, Statement: "Energy reserve is 52 of 93.", DisplayValues: []string{"52", "93"}, EvidenceIDs: []string{"energy"}},
	}
	input, eligible := BuildAIInsightInput(snapshot, "en", "overall", nil)
	if !eligible || len(input.Facts) != 1 || input.Facts[0].ID != "energy_authoritative_state" || input.DomainStates[0].DataState != "partial" {
		t.Fatalf("partial sleep leaked into overall packet: %#v, eligible=%v", input, eligible)
	}
	if _, eligible := BuildAIInsightInput(snapshot, "en", "sleep", nil); eligible {
		t.Fatal("partial sleep without safe facts became a domain opinion")
	}

	snapshot.NarrativeFacts = append(snapshot.NarrativeFacts,
		DailyInsightNarrativeFact{ID: "sleep_current_recorded_duration", Domain: "sleep", Fresh: true,
			Meaning: partialSleepCurrentDurationMeaning, Window: partialSleepCurrentDurationWindow,
			Statement: "Currently recorded sleep duration is 1.0 h. Available data do not confirm night completeness or sleep quality.", DisplayValues: []string{"1.0"}, EvidenceIDs: []string{"sleep-current-recorded-duration"}},
	)
	overall, overallEligible := BuildAIInsightInput(snapshot, "en", "overall", nil)
	if !overallEligible || len(overall.Facts) != 1 || overall.Facts[0].ID != "energy_authoritative_state" {
		t.Fatalf("partial Sleep fact entered Overall packet: %#v eligible=%v", overall, overallEligible)
	}
	sleep, eligible := BuildAIInsightInput(snapshot, "en", "sleep", nil)
	if !eligible || sleep.ServerInsight.State != "insufficient_data" || len(sleep.Facts) != 1 || sleep.Facts[0].ID != "sleep_current_recorded_duration" {
		t.Fatalf("partial sleep safe packet = %#v eligible=%v", sleep, eligible)
	}
	for _, fact := range sleep.Facts {
		if fact.Window == "" || fact.Meaning == "" {
			t.Fatalf("partial-safe fact lacks its own temporal semantics: %#v", fact)
		}
	}
	final := *snapshot
	final.Domains = append([]DailyInsightDomain(nil), snapshot.Domains...)
	final.Domains[0].DataState, final.Domains[0].Confidence, final.Domains[0].Insight.State = "fresh", "final", "insight"
	final.NarrativeFacts = []DailyInsightNarrativeFact{{ID: "sleep_canonical_comparison", Domain: "sleep", Fresh: true, Meaning: "latest completed sleep duration compared with recent completed-night average", Window: "latest completed night and recent completed nights", Statement: "Canonical sleep duration: 7.2 h.", EvidenceIDs: []string{"sleep-final"}}}
	finalInput, finalEligible := BuildAIInsightInput(&final, "en", "sleep", nil)
	if !finalEligible || AIInsightInputHash(sleep) == AIInsightInputHash(finalInput) {
		t.Fatal("partial-to-final sleep transition did not invalidate the provisional AI cache")
	}
}

func TestAIInsightRejectsPartialSleepCompletionInTextAndAction(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	snapshot.Domains[0].DataState = "partial"
	snapshot.Domains[0].Insight.State = "insufficient_data"
	snapshot.Domains[0].Insight.GapReason = "sleep_partial"
	snapshot.NarrativeFacts = []DailyInsightNarrativeFact{{ID: "sleep_current_recorded_duration", Domain: "sleep", Fresh: true,
		Meaning: partialSleepCurrentDurationMeaning, Window: partialSleepCurrentDurationWindow,
		Statement: "Currently recorded sleep duration is 1.0 h; completeness and quality are unconfirmed.", EvidenceIDs: []string{"sleep-current-recorded-duration"}}}
	input, eligible := BuildAIInsightInput(snapshot, "en", "sleep", nil)
	if !eligible {
		t.Fatal("partial-safe sleep input missing")
	}
	for _, candidate := range []AIInsightSlotResponse{
		{Version: AIInsightVersion, Locale: "en", Slot: "sleep", Insight: &AIInsightSection{Text: "This is a full night. This is a full night.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "agree"}},
		{Version: AIInsightVersion, Locale: "en", Slot: "sleep", Insight: &AIInsightSection{Text: "Last night was a full night.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "agree"}},
		{Version: AIInsightVersion, Locale: "en", Slot: "sleep", Insight: &AIInsightSection{Text: "The record proves a full night of sleep.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "agree"}},
		{Version: AIInsightVersion, Locale: "en", Slot: "sleep", Insight: &AIInsightSection{Text: "Completeness is unconfirmed.", AlternativeAction: "This is a completed night before planning the day.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "ru", Slot: "sleep", Insight: &AIInsightSection{Text: "Это завершённая ночь. Это завершённая ночь.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "agree"}},
		{Version: AIInsightVersion, Locale: "ru", Slot: "sleep", Insight: &AIInsightSection{Text: "Прошлая ночь была полной ночью.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "agree"}},
		{Version: AIInsightVersion, Locale: "sr", Slot: "sleep", Insight: &AIInsightSection{Text: "Ovo je završena noć. Ovo je završena noć.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "agree"}},
		{Version: AIInsightVersion, Locale: "sr", Slot: "sleep", Insight: &AIInsightSection{Text: "Prošla noć je bila cela noć.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "agree"}},
	} {
		candidateInput := input
		candidateInput.Locale = candidate.Locale
		if _, err := ValidateAIInsightSlot(candidateInput, candidate); err == nil {
			t.Fatalf("partial sleep completion passed: %#v", candidate)
		} else if validation, ok := err.(*AIInsightValidationError); !ok || validation.Code != "partial_sleep_completion" {
			t.Fatalf("partial sleep completion error = %#v", err)
		}
	}
	for _, candidate := range []AIInsightSlotResponse{
		{Version: AIInsightVersion, Locale: "en", Slot: "sleep", Insight: &AIInsightSection{Text: "We cannot say this is a full night.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "en", Slot: "sleep", Insight: &AIInsightSection{Text: "Last night was not a full night.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "ru", Slot: "sleep", Insight: &AIInsightSection{Text: "Нельзя утверждать, что это завершённая ночь.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "ru", Slot: "sleep", Insight: &AIInsightSection{Text: "Прошлая ночь не была полной ночью.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "sr", Slot: "sleep", Insight: &AIInsightSection{Text: "Ne možemo reći da je ovo završena noć.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "sr", Slot: "sleep", Insight: &AIInsightSection{Text: "Prošla noć nije bila cela noć.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "en", Slot: "sleep", Insight: &AIInsightSection{Text: "These data cannot infer a full night; completeness is unconfirmed.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "ru", Slot: "sleep", Insight: &AIInsightSection{Text: "По этим данным нельзя сделать вывод о полной ночи.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
		{Version: AIInsightVersion, Locale: "sr", Slot: "sleep", Insight: &AIInsightSection{Text: "Iz ovih podataka se ne može zaključiti da je to cela noć.", FactIDs: []string{"sleep_current_recorded_duration"}, Stance: "qualify"}},
	} {
		candidateInput := input
		candidateInput.Locale = candidate.Locale
		if _, err := ValidateAIInsightSlot(candidateInput, candidate); err != nil {
			t.Fatalf("truthful partial-sleep caveat rejected: %#v err=%v", candidate, err)
		}
	}
}

func TestAIInsightExplainsDistinctSleepComparisonWindows(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	snapshot.NarrativeFacts = []DailyInsightNarrativeFact{
		{ID: "sleep_canonical_comparison", Domain: "sleep", Fresh: true, Statement: "Canonical sleep duration: 7.5 h against a recent average of 7.0 h.", EvidenceIDs: []string{"sleep-current"}},
		{ID: "headline_sleep_total", Domain: "sleep", Fresh: true, Statement: "Sleep shift: 7.5 against a 6.8 baseline.", EvidenceIDs: []string{"sleep-headline"}},
	}
	input, eligible := BuildAIInsightInput(snapshot, "en", "sleep", nil)
	if !eligible || len(input.Facts) != 2 || !strings.Contains(input.Facts[0].Meaning, "including latest") || !strings.Contains(input.Facts[1].Meaning, "older") {
		t.Fatalf("sleep comparison windows remain ambiguous: %#v, eligible=%v", input, eligible)
	}
}

func TestAIInsightRecoveryReceivesFreshEnergyContext(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	snapshot.Domains[1] = DailyInsightDomain{Key: "recovery", DataState: "fresh", Confidence: "final",
		Insight: DailyInsight{State: "insight", Observation: "Readiness supports a normal session."}}
	snapshot.Domains = append(snapshot.Domains, DailyInsightDomain{Key: "energy", DataState: "fresh", Confidence: "final",
		Insight: DailyInsight{State: "insight", Observation: "Reserve is low; keep intensity light."}})
	snapshot.NarrativeFacts = append(snapshot.NarrativeFacts,
		DailyInsightNarrativeFact{ID: "readiness_current", Domain: "recovery", Fresh: true, Statement: "Readiness is optimal.", EvidenceIDs: []string{"recovery-evidence"}},
		DailyInsightNarrativeFact{ID: "energy_authoritative_state", Domain: "energy", Fresh: true, Statement: "Reserve is low; keep intensity light.", EvidenceIDs: []string{"energy-evidence"}})
	input, eligible := BuildAIInsightInput(snapshot, "en", "recovery", nil)
	if !eligible || len(input.Facts) != 2 || input.Facts[0].ID != "readiness_current" || input.Facts[1].ID != "energy_authoritative_state" || len(input.DomainStates) != 2 || input.DomainStates[1].DataState != "fresh" {
		t.Fatalf("Recovery lacks same-day Energy context: %#v eligible=%v", input, eligible)
	}
	changed := *snapshot
	changed.NarrativeFacts = append([]DailyInsightNarrativeFact(nil), snapshot.NarrativeFacts...)
	changed.NarrativeFacts[3].Statement = "Reserve is high; a normal session is fine."
	other, eligible := BuildAIInsightInput(&changed, "en", "recovery", nil)
	if !eligible || AIInsightInputHash(input) == AIInsightInputHash(other) {
		t.Fatal("Recovery cache hash ignored changed Energy context")
	}
	// A provisional Energy reading is disclosed as a state, not promoted to
	// a fresh fact that could justify a new cross-domain recommendation.
	snapshot.Domains[2].DataState, snapshot.Domains[2].Confidence = "partial", "provisional"
	partial, eligible := BuildAIInsightInput(snapshot, "en", "recovery", nil)
	if !eligible || len(partial.Facts) != 1 || len(partial.DomainStates) != 2 || partial.DomainStates[1].DataState != "partial" {
		t.Fatalf("partial Energy became Recovery evidence: %#v eligible=%v", partial, eligible)
	}
}

func TestAIInsightRecoveryMustCiteOwnDomainWithEnergyContext(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	snapshot.Domains[1].DataState = "fresh"
	snapshot.NarrativeFacts = []DailyInsightNarrativeFact{
		{ID: "readiness_current", Domain: "recovery", Fresh: true, Statement: "Readiness is fair.", EvidenceIDs: []string{"recovery-evidence"}},
		{ID: "energy_authoritative_state", Domain: "energy", Fresh: true, Statement: "Energy is low.", EvidenceIDs: []string{"energy-evidence"}},
	}
	snapshot.Domains = append(snapshot.Domains, DailyInsightDomain{Key: "energy", DataState: "fresh", Confidence: "final",
		Insight: DailyInsight{State: "insight", Observation: "Energy is low."}})
	input, eligible := BuildAIInsightInput(snapshot, "en", "recovery", nil)
	if !eligible {
		t.Fatal("Recovery input missing")
	}
	_, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "en", Slot: "recovery", Insight: &AIInsightSection{
		Text: "Energy is low, so take an easy day.", FactIDs: []string{"energy_authoritative_state"}, Stance: "qualify",
	}})
	if err == nil {
		t.Fatal("Recovery card accepted an Energy-only opinion")
	}
}

func TestAIInsightAcceptsGroundedDisagreementAndLongNaturalText(t *testing.T) {
	input, ok := BuildAIInsightInput(aiInsightTestSnapshot(), "en", "overall", nil)
	if !ok {
		t.Fatal("overall input missing")
	}
	longText := strings.Repeat("I would keep the day flexible rather than treat the server action as a rule. ", 8)
	candidate := AIInsightSlotResponse{Version: AIInsightVersion, Locale: "en", Slot: "overall", Insight: &AIInsightSection{
		Text: longText, FactIDs: []string{"sleep-short"}, Stance: "disagree", AlternativeAction: "Try a familiar easy walk.",
	}}
	insight, err := ValidateAIInsightSlot(input, candidate)
	if err != nil || insight == nil || insight.Stance != "disagree" || insight.EvidenceIDs[0] != "sleep-evidence" {
		t.Fatalf("validated = %#v err=%v", insight, err)
	}
	if _, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "en", Slot: "overall",
		Insight: &AIInsightSection{Text: "Your score is 99 today.", FactIDs: []string{"sleep-short"}, Stance: "agree"}}); err == nil {
		t.Fatal("invented number passed validation")
	}
	if _, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "en", Slot: "overall",
		Insight: &AIInsightSection{Text: "A useful day remains possible.", FactIDs: []string{"missing"}, Stance: "agree"}}); err == nil {
		t.Fatal("unknown fact ID passed validation")
	}
}

func TestAIInsightRejectsUnexpectedScriptInSerbian(t *testing.T) {
	input, ok := BuildAIInsightInput(aiInsightTestSnapshot(), "sr", "overall", nil)
	if !ok {
		t.Fatal("overall input missing")
	}
	for _, text := range []string{"Danas je plan fleksibilan מח.", "Danas je plan fleksibilan Ђ."} {
		_, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "sr", Slot: "overall", Insight: &AIInsightSection{
			Text: text, FactIDs: []string{"sleep-short"}, Stance: "qualify",
		}})
		if err == nil {
			t.Fatalf("unexpected script passed: %q", text)
		}
	}
}

func TestAIInsightPulseUnitsAreNotGenderAlternatives(t *testing.T) {
	for _, locale := range []string{"ru", "sr"} {
		unit := localizedNarrativeUnit(locale, "bpm")
		if err := validateAIInsightReaderCopy("72 "+unit+".", locale, ""); err != nil {
			t.Errorf("%s: %v", locale, err)
		}
		for _, s := range []string{"72 " + unit + " готов/готова", "72 " + unit + " spavao/la", "72 " + unit + "abc"} {
			if validateAIInsightReaderCopy(s, locale, "") == nil {
				t.Errorf("unexpected shorthand accepted: %s", s)
			}
		}
	}
}

func TestAIInsightRejectsEditingArtifactsAndGenderedAddress(t *testing.T) {
	for _, tc := range []struct {
		locale string
		text   string
	}{
		{"sr", "Danas biraj lakši tempo. [Correction: rewrite this sentence.]"},
		{"ru", "Прошлой ночью ты спал(а) дольше обычного."},
		{"ru", "Сегодня ты готов(а) к нагрузке."},
		{"ru", "Сегодня вы спали дольше обычного."},
		{"ru", "Ты сегодня спал дольше обычного."},
		{"ru", "Ты восстановился после сна."},
		{"sr", "Spavala/spavao si duže nego obično."},
		{"sr", "To ne znači da si potpuno oporavljen/a."},
		{"sr", "Poslednjih dana si se više kretao/la."},
		{"sr", "Danas si spavao duže nego obično."},
		{"sr", "Sačuvaj mirniji tempo.\u200c"},
	} {
		input, eligible := BuildAIInsightInput(aiInsightTestSnapshot(), tc.locale, "overall", nil)
		if !eligible {
			t.Fatal("overall input missing")
		}
		_, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: tc.locale, Slot: "overall", Insight: &AIInsightSection{
			Text: tc.text, FactIDs: []string{"sleep-short"}, Stance: "qualify",
		}})
		if err == nil {
			t.Fatalf("user-visible editing or gender artifact passed: %q", tc.text)
		}
	}
	for _, tc := range []struct{ locale, text string }{
		{"ru", "Сегодня выбирай комфортный темп и при необходимости сделай паузу."},
		{"ru", "Ты можешь выбрать комфортный темп и сделать паузу."},
		{"ru", "Ты видишь сигнал."},
		{"ru", "Ты можешь выбрать интервал."},
		{"sr", "Danas biraj prijatan tempo i napravi pauzu ako ti prija."},
		{"sr", "Danas si u umerenoj zoni; biraj prijatan tempo."},
		{"sr", "Podaci ukazuju na mirniji tempo, ali izbor ostaje otvoren."},
		{"sr", "Ne bih da menjaš plan samo zbog jednog signala."},
	} {
		input, _ := BuildAIInsightInput(aiInsightTestSnapshot(), tc.locale, "overall", nil)
		_, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: tc.locale, Slot: "overall", Insight: &AIInsightSection{
			Text: tc.text, FactIDs: []string{"sleep-short"}, Stance: "qualify",
		}})
		if err != nil {
			t.Fatalf("natural gender-neutral prose rejected: %q: %v", tc.text, err)
		}
	}
	srInput, _ := BuildAIInsightInput(aiInsightTestSnapshot(), "sr", "overall", nil)
	for _, text := range []string{
		"Primetio sam razliku u oporavku.",
		"Ja sam zaključila da je potreban odmor.",
		"Zato bih danas izbegla veći napor.",
		"Zato bih dan držao laganim.",
		"Ne bih menjao plan samo zbog jednog signala.",
		"Zato bih preporuku za lakši tempo shvatio kao okvir, ne pravilo.",
		"Zato bih preporuku za normalan trening ublažio.",
		"Zato bih zadržao mirniji tempo.",
		"Uz energiju nižu od očekivane, pa bih tvrdnju o većem naporu uzela s rezervom.",
		"Energetska procena je označena kao privremena, pa bih tvrdnju da je normalan trening sigurno u redu uzela s rezervom.",
		"Podaci ukazuju da si danas spreman za veći napor.",
		"Podaci ukazuju da si danas spremna za veći napor.",
		"Spreman si za veći napor.",
		"Preporučio bih mirniji tempo.",
	} {
		_, err := ValidateAIInsightSlot(srInput, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "sr", Slot: "overall", Insight: &AIInsightSection{
			Text: text, FactIDs: []string{"sleep-short"}, Stance: "qualify",
		}})
		if err == nil {
			t.Fatalf("gender-marked Serbian AI voice passed: %q", text)
		}
	}
	input, _ := BuildAIInsightInput(aiInsightTestSnapshot(), "ru", "overall", nil)
	for _, text := range []string{
		"Оцени, насколько ты готов сегодня к более высокой нагрузке.",
		"Проверь, насколько ты готова сегодня к более высокой нагрузке.",
		"Готов ли ты сегодня к более высокой нагрузке?",
		"Сегодня ты можешь быть более готовым или готовой к нагрузке.",
	} {
		_, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "ru", Slot: "overall", Insight: &AIInsightSection{
			Text: text, FactIDs: []string{"sleep-short"}, Stance: "qualify",
		}})
		if err == nil {
			t.Fatalf("gender-marked Russian reader state passed reader-copy guard: %q", text)
		}
	}
	_, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "ru", Slot: "overall", Insight: &AIInsightSection{
		Text: "Выбирай комфортный темп.", AlternativeAction: "Ты вчера спал дольше обычного.", FactIDs: []string{"sleep-short"}, Stance: "qualify",
	}})
	if err == nil {
		t.Fatal("gendered alternative action passed reader-copy guard")
	}
}

func TestApplyAIInsightDoesNotMutateServerSnapshot(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	insight := &DailyInsightAIInsight{Text: "I read this differently.", Stance: "disagree", FactIDs: []string{"sleep-short"}}
	out, err := ApplyAIInsightSlot(snapshot, "sleep", insight)
	if err != nil || out.Domains[0].AIInsight == nil || snapshot.Domains[0].AIInsight != nil || out.Primary.Observation != snapshot.Primary.Observation {
		t.Fatalf("apply = %#v err=%v", out, err)
	}
	out.Domains[0].AIInsight.FactIDs[0] = "changed"
	if insight.FactIDs[0] != "sleep-short" {
		t.Fatal("insight slices were aliased")
	}
}

func TestAIInsightLocaleChecksDoNotCrossFieldBoundaries(t *testing.T) {
	input, _ := BuildAIInsightInput(aiInsightTestSnapshot(), "ru", "overall", nil)
	// Each field is neutral in its own grammatical context. Joining them
	// invents "ты спал", which does not occur in either field.
	_, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "ru", Slot: "overall", Insight: &AIInsightSection{
		Text: "Выбор делаешь ты", AlternativeAction: "Спал интерес к нагрузке? Можно выбрать прогулку.", FactIDs: []string{"sleep-short"}, Stance: "qualify",
	}})
	if err != nil {
		t.Fatalf("grammar crossed the field boundary: %v", err)
	}
}

func TestApplyNilAIInsightKeepsIndependentServerInsight(t *testing.T) {
	snapshot := aiInsightTestSnapshot()
	server := snapshot.Domains[0].Insight
	out, err := ApplyAIInsightSlot(snapshot, "sleep", nil)
	if err != nil || out.Domains[0].AIInsight != nil || out.Domains[0].Insight.Observation != server.Observation || out.Domains[0].Insight.Meaning != server.Meaning || snapshot.Domains[0].AIInsight != nil {
		t.Fatalf("nil AI changed server fallback: out=%#v err=%v", out, err)
	}
}

func aiInsightEnergyTestInput(t *testing.T, bank EnergyBank) AIInsightInput {
	t.Helper()
	bank.ActionVerdict, bank.VerdictReason = "moderate", "Reserve is steady."
	snapshot := BuildDailyInsightSnapshot(&BriefingResponse{Date: "2026-12-03", EnergyBank: &bank}, "en")
	if snapshot == nil {
		t.Fatal("missing snapshot")
	}
	input, ok := BuildAIInsightInput(snapshot, "en", "energy", nil)
	if !ok {
		t.Fatalf("energy slot not eligible: %#v", snapshot.Domains)
	}
	return input
}

func validateEnergyAIText(input AIInsightInput, text string) error {
	_, err := ValidateAIInsightSlot(input, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "en", Slot: "energy",
		Insight: &AIInsightSection{Text: text, FactIDs: []string{"energy_authoritative_state"}, Stance: "agree"}})
	return err
}

func TestAIInsightEnergyAcceptsServerDisplayedZeroValues(t *testing.T) {
	input := aiInsightEnergyTestInput(t, EnergyBank{Current: 88, Capacity: 88, DrainSoFar: 0, Strain: 0, Stress: 0})
	if err := validateEnergyAIText(input, "Drain is 0 so far, strain is 0 and stress is 0, so the 88 reserve is untouched."); err != nil {
		t.Fatalf("displayed zero values rejected: %v", err)
	}
}

func TestAIInsightEnergyScaleBoundsAreNotClaimedValues(t *testing.T) {
	// Production 2026-12-03: no displayed value was 0, and the model described
	// the score range ("0-100 scale"), whose leading 0 was rejected.
	input := aiInsightEnergyTestInput(t, EnergyBank{Current: 62, Capacity: 84, MorningLevel: intPtr(84), DrainSoFar: 22, Strain: 11, Stress: 9})
	for _, text := range []string{
		"Reserve is 62 of 84 on a 0-100 scale, with drain 22.",
		"Reserve is 62 of 84 on a scale from 0 to 100.",
		"Reserve is 62 of 84 on a 0–100 scale.",
		"Reserve is 62 of 84 on a 0 – 100 scale.",
	} {
		if err := validateEnergyAIText(input, text); err != nil {
			t.Errorf("scale description rejected for %q: %v", text, err)
		}
	}
}

func TestNarrativeScaleBoundsCoverRussianAndSerbianPhrasing(t *testing.T) {
	for _, text := range []string{
		"по шкале от 0 до 100",
		"по шкале от 0\u00a0до\u00a0100",
		"на шкали од 0 до 100",
		"na skali od 0 do 100",
		"скала 0\u202f–\u202f100",
	} {
		if tokens := narrativeNumericTokens(stripNarrativeScaleBounds(text)); len(tokens) != 0 {
			t.Errorf("scale phrase %q left numeric tokens %v", text, tokens)
		}
	}
	for _, text := range []string{"от 0 до 90", "резерв вырос от 0 до 100", "rezerva je porasla od 0 do 100"} {
		if tokens := narrativeNumericTokens(stripNarrativeScaleBounds(text)); len(tokens) == 0 {
			t.Fatalf("%q lost its numbers without a scale word", text)
		}
	}
	if tokens := narrativeNumericTokens(stripNarrativeScaleBounds("от 0 до 90")); len(tokens) == 0 {
		t.Error("a 0-90 range must still be validated")
	}
}

func TestAIInsightEnergyStillRejectsHallucinatedNumbers(t *testing.T) {
	input := aiInsightEnergyTestInput(t, EnergyBank{Current: 62, Capacity: 84, MorningLevel: intPtr(84), DrainSoFar: 22, Strain: 11, Stress: 9})
	for _, text := range []string{
		"Reserve is 62 of 84 with 0 drain.",             // a bare zero is still a claim
		"Reserve is 62 of 84, drain 37.",                // invented value
		"Reserve is 62 on a 0-90 scale.",                // not the 0-100 pair
		"Reserve is 62 on a 10-100 scale.",              // not a 0-100 range
		"Reserve is 62 of 84 on a 0-100 scale, drain 7", // scale exempt, drain is not
		"Reserve rose from 0 to 100 today.",             // measured range, not a scale
		"Drain ranged from 0 to 100 today.",             // measured range, not a scale
	} {
		if err := validateEnergyAIText(input, text); err == nil || !strings.Contains(err.Error(), "server display catalog") {
			t.Errorf("text %q error = %v, want display catalog rejection", text, err)
		}
	}
}

func TestDayPartOnlyInvalidatesOverview(t *testing.T) {
	s := aiInsightTestSnapshot()
	for _, slot := range []string{"overall", "sleep"} {
		hash := func(part string) string {
			s.DayPart = part
			in, ok := BuildAIInsightInput(s, "en", slot, nil)
			if !ok {
				t.Fatal(slot)
			}
			return AIInsightInputHash(in)
		}
		if (hash("morning") == hash("evening")) != (slot == "sleep") {
			t.Fatal(slot)
		}
	}
}

func TestEveningActivityIsDateScoped(t *testing.T) {
	snap := aiInsightTestSnapshot()
	b := &BriefingResponse{Date: snap.Date, RawMetrics: &RawMetrics{LastDate: snap.Date, StepsToday: 4321}}
	snap.EveningActivity = EveningActivityFact(b, "ru")
	for _, part := range []string{"morning", "day", "evening"} {
		snap.DayPart = part
		in, ok := BuildAIInsightInput(snap, "ru", "overall", nil)
		if !ok || in.HasEveningActivity() != (part == "evening") {
			t.Fatalf("unexpected activity for %s", part)
		}
	}
	b.RawMetrics.LastDate = "2026-01-01"
	if EveningActivityFact(b, "ru") != nil {
		t.Fatal("stale count")
	}
	b.RawMetrics.LastDate = snap.Date
	b.RawMetrics.StepsToday = 0
	if EveningActivityFact(b, "ru") != nil {
		t.Fatal("assumed inactivity")
	}
}

func TestPersonalHistoryOnlyChangesOverallEvidence(t *testing.T) {
	s := aiInsightTestSnapshot()
	initial, _ := BuildAIInsightInput(s, "en", "overall", nil)
	s.PersonalFacts = []DailyInsightNarrativeFact{{ID: "prior_workout_1", Fresh: true}, {ID: "prior_workout_2"}}
	in, ok := BuildAIInsightInput(s, "en", "overall", nil)
	hash := AIInsightInputHash(in)
	if !ok || len(in.Facts) != 2 || hash == AIInsightInputHash(initial) {
		t.Fatal(in)
	}
	in.RecentTopics = [][]string{{"prior_workout_1"}}
	in.PreviousHeadlines = []string{"Earlier headline."}
	in.PreviousCard = &PreviousCard{Date: in.Date, Updated: []string{"today_steps"}}
	if hash != AIInsightInputHash(in) {
		t.Fatal("self invalidation")
	}
	domain, _ := BuildAIInsightInput(s, "en", "sleep", nil)
	if len(domain.Facts) != 1 {
		t.Fatal(domain)
	}
	s.NarrativeFacts = nil
	if _, ok := BuildAIInsightInput(s, "en", "overall", nil); ok {
		t.Fatal("history alone enabled generation")
	}
}

func TestHistoryValuesRequireExactCitation(t *testing.T) {
	const workout = "prior_workout_1"
	const yesterday = "history_morning_recovery_2026-12-13"
	const earlier = "history_morning_recovery_2026-12-12"
	const start = "history_morning_recovery_2026-12-11"
	const median = "history_morning_recovery_median"
	const current = "readiness_current"
	in := AIInsightInput{Date: "2026-12-14", Locale: "ru", Slot: "overall", Facts: []DailyInsightNarrativeFact{
		{ID: workout, Fresh: true, Meaning: "completed session on 2026-12-10", DisplayValues: []string{"19"}},
		{ID: yesterday, Fresh: true, Window: "2026-12-13", DisplayValues: []string{"73"}},
		{ID: start, Fresh: true, Window: "2026-12-11", DisplayValues: []string{"51"}},
		{ID: earlier, Fresh: true, Window: "2026-12-12", DisplayValues: []string{"56"}},
		{ID: median, Fresh: true, DisplayValues: []string{"70.5"}},
		{ID: current, Fresh: true, DisplayValues: []string{"74", "100"}},
		{ID: "weekly_history", Fresh: true, Statement: "2026-12-13 morning_recovery=73 prior_workout_1"},
	}}
	for _, tc := range []struct {
		text  string
		ids   []string
		valid bool
	}{
		{"Сегодня восстановление снова немного выше вчерашнего — оно росло и два предыдущих дня.", []string{earlier, yesterday, current}, false},
		{"Утреннее восстановление растёт уже третий день подряд.", []string{start, earlier, yesterday, current}, true},
		{"Утреннее восстановление растёт уже третий день подряд.", []string{start, yesterday, current, median}, false},
		{"Утреннее восстановление растёт уже третий день подряд.", []string{earlier, yesterday, current, median}, false},
		{"Утреннее восстановление растёт второй день подряд.", []string{earlier, yesterday, current}, true},
		{"10 декабря прогулка длилась 19 минут. Сегодня оценка 74.", []string{current, workout}, true},
		{"11 декабря прогулка длилась 19 минут. Сегодня оценка 74.", []string{current, workout}, false},
		{"Сегодня оценка 10.", []string{current, workout}, false},
		{"Восстановление выросло с 56 позавчера до 73 вчера. Сегодня 74.", []string{earlier, yesterday, current}, true},
		{"13 декабря оценка была 73, сегодня 74.", []string{yesterday, current}, true},
		{"Сегодня 74, медиана за 28 дней — 70,5.", []string{current, median}, true},
		{"Вчера было 73.", []string{yesterday}, false},
		{"Вчера было 74.", []string{current}, false},
		{"Позавчера было 73.", []string{current, yesterday}, false},
		{"13  ДЕКАБРЯ было 73. Сегодня 74.", []string{current, yesterday}, true},
		{"Вчера было 73.", []string{current, earlier}, false},
		{"Вчера было 73.", []string{current, "weekly_history"}, false},
		{"12 декабря оценка была 73.", []string{yesterday, current}, false},
		{"Сегодня восстановление 13.", []string{yesterday, current}, false},
		{"Вчера было 28.", []string{median, current}, false},
		{"Вчера было 1.", []string{current, "weekly_history"}, false},
		{"12 декабря оценка была 73, 13 декабря — 56.", []string{current, earlier, yesterday}, false},
		{"Вчера было 57.", []string{current, earlier, yesterday}, false},
	} {
		_, err := ValidateAIInsightSlot(in, AIInsightSlotResponse{Version: AIInsightVersion, Slot: "overall", Locale: "ru", Insight: &AIInsightSection{Text: tc.text, FactIDs: tc.ids}})
		if (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.text, err)
		}
	}
}

func TestOverviewSyncOrderAndCorrections(t *testing.T) {
	in := AIInsightInput{Slot: "overall", Date: "2026-12-14", DayPart: "evening", Facts: []DailyInsightNarrativeFact{{ID: "today_rest", Statement: "Nap"}, {ID: "prior_workout_1", Statement: "Walk"}}}
	hash := AIInsightInputHash(in)
	if in.Facts[0].ID != "today_rest" {
		t.Fatal("writer order was mutated")
	}
	in.Facts[0], in.Facts[1] = in.Facts[1], in.Facts[0]
	in.PreviousHeadlines = []string{"New title"}
	if AIInsightInputHash(in) != hash {
		t.Fatal("repeat sync restarted generation")
	}
	in.Facts[0].Statement = "Corrected walk"
	if AIInsightInputHash(in) == hash {
		t.Fatal("late correction ignored")
	}
	in.Facts[0].Statement = "Walk"
	in.Date = "2026-12-15"
	if AIInsightInputHash(in) == hash {
		t.Fatal("reused a different local day")
	}
}

func TestReaderCopyRejectsSourceLetters(t *testing.T) {
	for _, s := range []string{"Утром выше обычного (A, B).", "Запас сил уменьшился (A)."} {
		if validateAIInsightReaderCopy(s, "ru", "") == nil {
			t.Fatal(s)
		}
	}
	if err := validateAIInsightReaderCopy("Утром выше обычного.", "ru", ""); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryFreshMorningComparison(t *testing.T) {
	s := aiInsightTestSnapshot()
	s.Domains[1].DataState = "fresh"
	s.Domains[1].Confidence = "final"
	s.NarrativeFacts = []DailyInsightNarrativeFact{{ID: "readiness_current", Domain: "recovery", Fresh: true, Statement: "Current recovery."}}
	s.PersonalFacts = []DailyInsightNarrativeFact{{ID: "morning_comparison", Domain: "recovery", Fresh: true, Statement: "Lower than yesterday."}, {ID: "weekly_history", Fresh: true, Statement: "private history"}}
	in, ok := BuildAIInsightInput(s, "ru", "recovery", nil)
	if !ok || len(in.Facts) != 2 || in.Facts[1].ID != "morning_comparison" {
		t.Fatal(in)
	}
	s.PersonalFacts[0].Fresh = false
	after, _ := BuildAIInsightInput(s, "ru", "recovery", nil)
	if len(after.Facts) != 1 || AIInsightInputHash(after) == AIInsightInputHash(in) {
		t.Fatal("stale morning comparison")
	}
}

func TestEnergyCardIncludesOnlyFreshBoundedComparisons(t *testing.T) {
	snap := aiInsightTestSnapshot()
	snap.Domains = []DailyInsightDomain{{Key: "energy", Confidence: "final", DataState: "fresh", Insight: DailyInsight{State: "insight"}}}
	snap.NarrativeFacts = []DailyInsightNarrativeFact{{ID: "energy_authoritative_state", Domain: "energy", Fresh: true, Statement: "Reserve."}}
	snap.PersonalFacts = []DailyInsightNarrativeFact{
		{ID: "energy_same_hour", Fresh: true, Domain: "energy", Statement: "Below usual."},
		{ID: "today_energy_path", Fresh: false, Domain: "energy", Statement: "Stale."},
		{ID: "today_stress", Fresh: true, Domain: "activity", Statement: "Unrelated."},
	}
	in, ok := BuildAIInsightInput(snap, "ru", "energy", nil)
	if !ok || len(in.Facts) != 2 || in.Facts[1].ID != "energy_same_hour" {
		t.Fatalf("unexpected input %v %v", in.DomainStates, in.Facts)
	}
	english, _ := BuildAIInsightInput(snap, "en", "energy", nil)
	if len(english.Facts) != 1 {
		t.Fatal("changed other locales")
	}
}

func TestSleepDurationWordingMatchesCanonicalDelta(t *testing.T) {
	for _, tc := range []struct {
		delta int
		want  string
	}{
		{0, "близок"}, {5, "близок"}, {-7, "чуть короче"}, {24, "был длиннее"}, {-30, "на полчаса короче"}, {46, "больше чем на полчаса длиннее"}, {60, "на час длиннее"}, {-98, "больше чем на час короче"},
	} {
		if got := sleepDurationWording("ru", 8+float64(tc.delta)/60, 8); !strings.Contains(got, tc.want) {
			t.Errorf("%d min: %s", tc.delta, got)
		}
	}
	if sleepDurationWording("ru", 8, 0) != "" || sleepDurationWording("en", 8, 7) != "" {
		t.Fatal("unexpected comparison")
	}
}

func TestReserveAndSleepPairWording(t *testing.T) {
	morning := 80
	if reserveWording("ru", &EnergyBank{Current: 5}) != "" {
		t.Fatal("missing morning")
	}
	for n, phrase := range map[int]string{40: "осталась половина", 39: "меньше половины", 41: "больше половины", 8: "совсем немного", 0: "исчерпан"} {
		if s := reserveWording("ru", &EnergyBank{MorningLevel: &morning, Current: n}); !strings.Contains(s, phrase) {
			t.Fatal(s)
		}
	}
	if sleepPairWording("ru", 7.001, 7) != "" || !strings.Contains(sleepPairWording("ru", 6, 7.2), "короче") || !strings.Contains(sleepPairWording("ru", 7.8, 7), "длиннее") {
		t.Fatal("incorrect night comparison")
	}
}

func TestExplanationFactsRequireMatchingFinalAnchor(t *testing.T) {
	s := aiInsightTestSnapshot()
	s.Domains[0].Confidence = "final"
	s.NarrativeFacts[0].ID = "sleep_recorded_architecture"
	s.ExplanationFacts = []DailyInsightNarrativeFact{{ID: "sleep_phase_reference", Fresh: true, Window: s.Date, Domain: "sleep", Statement: "deep sleep comparison"}}
	for _, slot := range []string{"overall", "sleep"} {
		in, ok := BuildAIInsightInput(s, "ru", slot, nil)
		if !ok || len(in.Facts) != 2 {
			t.Fatal(slot, in.Facts)
		}
		s.ExplanationFacts[0].Window = "2020-01-01"
		stale, _ := BuildAIInsightInput(s, "ru", slot, nil)
		if len(stale.Facts) != 1 || AIInsightInputHash(in) == AIInsightInputHash(stale) {
			t.Fatal("stale evidence or stale hash")
		}
		s.ExplanationFacts[0].Window = s.Date
		s.Domains[0].Confidence = "provisional"
		partial, _ := BuildAIInsightInput(s, "ru", slot, nil)
		if len(partial.Facts) > 1 {
			t.Fatal("provisional night included")
		}
		s.Domains[0].Confidence = "final"
	}
}

func TestPartialEvidenceRequiresCitedDomain(t *testing.T) {
	in := AIInsightInput{Slot: "overall", Locale: "ru", Facts: []DailyInsightNarrativeFact{{ID: "today_steps", Domain: "activity", Fresh: true}, {ID: "sleep_current_recorded_duration", Domain: "sleep", Fresh: true}}, DomainStates: []AIInsightDomainState{{Domain: "sleep", DataState: "partial"}}}
	for _, id := range []string{"today_steps", "sleep_current_recorded_duration"} {
		want := id != "today_steps"
		section := &AIInsightSection{Text: "Есть запись.", FactIDs: []string{id}, PartialEvidence: !want}
		got, err := ValidateAIInsightSlot(in, AIInsightSlotResponse{Version: AIInsightVersion, Locale: "ru", Slot: "overall", Insight: section})
		if err != nil || got == nil || got.PartialEvidence != want {
			t.Fatal(id, err, got)
		}
		b, err := json.Marshal(got)
		if err != nil || strings.Contains(string(b), "partial_evidence") != want {
			t.Fatal(string(b), err)
		}
	}
}

func TestReaderGenderIsTheChosenOne(t *testing.T) {
	for _, c := range []struct{ locale, text, gender string }{
		{"ru", "Ты хорошо спал этой ночью.", ReaderGenderMasculine},
		{"ru", "Ты хорошо спала этой ночью.", ReaderGenderFeminine},
		{"ru", "Ты сегодня устала.", ReaderGenderFeminine},
		{"sr", "Noćas si dobro spavao.", ReaderGenderMasculine},
		{"sr", "Spavala si 6 sati.", ReaderGenderFeminine},
		{"sr", "Danas si umoran.", ReaderGenderMasculine},
	} {
		for _, gender := range []string{"", ReaderGenderMasculine, ReaderGenderFeminine} {
			err := validateAIInsightReaderCopy(c.text, c.locale, gender)
			if (err == nil) != (gender == c.gender) {
				t.Errorf("%q for %q: %v", c.text, gender, err)
			}
		}
	}
}

// Every form the validators know has its gender recognized.
func TestReaderGenderOfEveryForm(t *testing.T) {
	for _, pair := range [][2]string{
		{"ты спал", "ты спала"}, {"ты восстановился", "ты восстановилась"}, {"ты готов", "ты готова"},
		{"ты уверен", "ты уверена"}, {"ты устал", "ты устала"}, {"ты отдохнувший", "ты отдохнувшая"},
		{"отдохнувший ли ты", "отдохнувшая ли ты"}, {"готов ли ты", "готова ли ты"}, {"выспался", "выспалась"},
		{"должен", "должна"}, {"сам", "сама"}, {"набрал", "набрала"},
		{"si dobro spavao", "si dobro spavala"}, {"video si", "videla si"}, {"nisi čuo", "nisi čula"}, {"umoran si", "umorna si"},
		{"si spreman", "si spremna"}, {"si oporavljen", "si oporavljena"}, {"si siguran", "si sigurna"}, {"odmoran", "odmorna"},
	} {
		for i, gender := range []string{ReaderGenderMasculine, ReaderGenderFeminine} {
			if !ReaderGenderAgrees(" "+pair[i]+",", gender) || ReaderGenderAgrees(pair[1-i], gender) {
				t.Errorf("%q / %q: wrong for %s", pair[0], pair[1], gender)
			}
		}
	}
}

func TestReaderGenderChecksEveryWord(t *testing.T) {
	for text, want := range map[string]string{
		"ты спал после футбола": ReaderGenderMasculine, "ты спала после футбола": ReaderGenderFeminine,
		"ты сначала спал": ReaderGenderMasculine, "ты спал и восстановилась": "", "si spavao i odmarala": "",
		"si spavala posle posla": ReaderGenderFeminine,
	} {
		for _, gender := range []string{ReaderGenderMasculine, ReaderGenderFeminine} {
			if ReaderGenderAgrees(text, gender) != (gender == want) {
				t.Errorf("%q for %s", text, gender)
			}
		}
	}
}
