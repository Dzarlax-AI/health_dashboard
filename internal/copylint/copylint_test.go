package copylint

import (
	"strings"
	"testing"
)

func TestCopylintCatchesViolations(t *testing.T) {
	for _, tc := range []struct{ lang, text, want string }{
		{"en", "Above your baseline.", "baseline"},
		{"en", "SD from usual", "SD"},
		{"en", "Past the threshold.", "threshold"},
		{"ru", "Показатель HRV", "HRV"},
		{"ru", "Сон в sleep", "Latin"},
		{"ru", "Как ваше сердце", "formal address"},
		{"ru", "Отдохните сегодня", "formal imperative"},
		{"sr", "Vaše srce", "formal address"},
		{"sr", "Odmorite se danas", "formal imperative"},
	} {
		problems := CheckCatalog(tc.lang, tc.text)
		if !strings.Contains(strings.Join(problems, "|"), tc.want) {
			t.Errorf("%s %q: want a problem mentioning %q, got %v", tc.lang, tc.text, tc.want, problems)
		}
	}
	for _, tc := range []struct{ lang, text string }{
		{"sr", "Danas se odmori, puls je viši nego obično."},
		{"ru", "REM, SpO₂ и VO₂ max на Apple Watch {value}"},
		{"en", "Your usual range, 3 %s"},
	} {
		if problems := CheckCatalog(tc.lang, tc.text); len(problems) != 0 {
			t.Errorf("%s %q flagged: %v", tc.lang, tc.text, problems)
		}
	}
	// The shared Check leaves the catalog-only terms alone.
	if problems := Check("en", "Past the threshold."); len(problems) != 0 {
		t.Errorf("Check flagged a catalog-only term: %v", problems)
	}
}
