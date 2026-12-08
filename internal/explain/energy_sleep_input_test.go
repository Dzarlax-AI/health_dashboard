package explain

import (
	"strings"
	"testing"

	"health-receiver/internal/health"
)

// Formula 5 flags are notes, never an estimate: a night without sleep data,
// unrecorded awake time and a duration-only night read neutrally in every
// language, and a held day names the date its value comes from.
func TestPresentEnergySleepInputFlags(t *testing.T) {
	notes := func(flags []string, valueDate, lang string) []string {
		e := health.NewEnergyExplanation("2026-12-05", &health.EnergyBank{
			Capacity: 61, Current: 41, DisplayBand: "medium", DrainSoFar: 20, ActionVerdict: "moderate", Flags: flags,
		}, nil, nil)
		e.ValueDate = valueDate
		if e.Status != health.EnergyExplanationCalculated {
			t.Fatalf("%v: status %q, want calculated (nothing is imputed)", flags, e.Status)
		}
		var out []string
		for _, b := range PresentEnergy(e, DefaultCatalog, lang).Blocks {
			if b.Type == BlockNotes {
				for _, it := range b.Items {
					out = append(out, it.Text)
				}
			}
		}
		return out
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		for _, flag := range []string{"missing_sleep_input", "efficiency_unknown", "duration_only"} {
			got := notes([]string{flag}, "", lang)
			for _, n := range got {
				if strings.Contains(n, "{") {
					t.Errorf("%s/%s: unresolved placeholder in %q", lang, flag, n)
				}
			}
			if len(got) < 2 { // the scale note plus the flag note
				t.Errorf("%s/%s: no note rendered: %v", lang, flag, got)
			}
		}
		dated := strings.Join(notes([]string{"missing_sleep_input"}, "2026-12-03", lang), " ")
		if !strings.Contains(dated, "2026-12-03") {
			t.Errorf("%s: held day does not show the date of the value: %q", lang, dated)
		}
		if strings.Contains(strings.Join(notes([]string{"missing_sleep_input"}, "", lang), " "), "2026-") {
			t.Errorf("%s: no date expected without ValueDate", lang)
		}
	}
}
