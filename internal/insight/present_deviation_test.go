package insight

import (
	"strings"
	"testing"
)

// A tile outside its usual range with no finding behind it (HRV above usual for one
// day) is a "deviation" domain: it is told by its tile in every language, and never
// by an empty line. The old "omitted" state without a finding reads the same way.
func TestDeviationDomainIsToldByItsTile(t *testing.T) {
	want := map[string]string{"en": "above usual", "ru": "выше обычного", "sr": "iznad uobičajenog"}
	for _, state := range []string{"deviation", "omitted"} {
		for _, lang := range []string{"en", "ru", "sr"} {
			res := &Result{
				Schema: "insight_day/3", PolicyRev: "rev",
				Verdict: ResultVerdict{State: "ready", Mode: "moderate", ReasonKey: "verdict.reason.mode_only"},
				Monitor: []ResultTile{{Key: "hrv", Value: f64(49.3), Unit: "ms", UsualLow: f64(27.1), UsualHigh: f64(42.7), State: "above"}},
				Domains: []ResultDomain{{Key: "recovery", State: state}},
			}
			v := renderLang(t, lang, SourceExact, res)
			line := v.DomainTexts["recovery"]
			if !strings.Contains(line, want[lang]) {
				t.Fatalf("%s %s: recovery domain text %q must name the deviation (%q)", lang, state, line, want[lang])
			}
			if len(v.Findings) != 0 || len(v.Lines) != 0 {
				t.Fatalf("%s %s: no finding expected: %+v %+v", lang, state, v.Findings, v.Lines)
			}
		}
	}
}
