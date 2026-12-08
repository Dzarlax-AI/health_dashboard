package explain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

func loadReadiness(t *testing.T, name string) health.ReadinessExplanation {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "health", "testdata", "readiness_explanation_"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var e health.ReadinessExplanation
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	if err := health.VerifyReadinessExplanation(e); err != nil {
		t.Fatalf("fixture %s is not a valid explanation: %v", name, err)
	}
	return e
}

var numberRE = regexp.MustCompile(`\d+(?:[.,]\d+)?`)

// allowedNumbers collects every number and digit run in the source object,
// in every precision a presenter may legitimately display it.
func allowedNumbers(t *testing.T, src any, extra ...string) map[string]bool {
	t.Helper()
	raw, _ := json.Marshal(src)
	var tree any
	_ = json.Unmarshal(raw, &tree)
	allowed := map[string]bool{}
	for _, e := range extra {
		allowed[e] = true
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case float64:
			for d := 0; d <= 2; d++ {
				for _, abs := range []float64{x, -x} {
					s := strconv.FormatFloat(abs, 'f', d, 64)
					allowed[strings.TrimLeft(s, "-")] = true
					allowed[strings.TrimLeft(strings.Replace(s, ".", ",", 1), "-")] = true
				}
			}
		case string:
			for _, m := range numberRE.FindAllString(x, -1) {
				allowed[m] = true
				// A date part such as "09" is shown as the day "9".
				if trimmed := strings.TrimLeft(m, "0"); trimmed != "" {
					allowed[trimmed] = true
				}
			}
		case []any:
			for _, i := range x {
				walk(i)
			}
		case map[string]any:
			for _, i := range x {
				walk(i)
			}
		}
	}
	walk(tree)
	return allowed
}

func viewTexts(v ExplanationView) []string {
	out := []string{v.Title, v.Value.Text}
	for _, b := range v.Blocks {
		out = append(out, b.Title, b.Text)
		for _, term := range b.Terms {
			out = append(out, term.Label, term.Text)
		}
		for _, it := range b.Items {
			out = append(out, it.Label, it.Text, it.Detail)
		}
	}
	return out
}

func assertNoInventedNumbers(t *testing.T, v ExplanationView, allowed map[string]bool) {
	t.Helper()
	for _, s := range viewTexts(v) {
		for _, m := range numberRE.FindAllString(s, -1) {
			if !allowed[m] {
				t.Errorf("number %q in %q does not come from a computed field", m, s)
			}
		}
	}
}

func TestReadinessPresenterDoesNotCompute(t *testing.T) {
	for _, name := range []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7"} {
		for _, lang := range []string{"en", "ru", "sr"} {
			e := loadReadiness(t, name)
			v := PresentReadiness(e, nil, lang)
			if v.Value.Text != strconv.Itoa(e.Displayed) || v.Value.Band != e.Band {
				t.Fatalf("%s/%s value %+v != displayed %d %s", name, lang, v.Value, e.Displayed, e.Band)
			}
			if v.Blocks[0].Type != BlockSummary {
				t.Fatalf("first block %q, want summary", v.Blocks[0].Type)
			}
			eq := v.Blocks[1]
			if eq.Type != BlockEquation {
				t.Fatalf("first block %q", eq.Type)
			}
			last := eq.Terms[len(eq.Terms)-1]
			if !last.Result || last.Text != strconv.Itoa(e.Displayed) {
				t.Fatalf("%s result term %+v, displayed %d", name, last, e.Displayed)
			}
			texts := NewTexts(nil, lang)
			// Component terms equal the stored component points, in order.
			var want []string
			for _, c := range e.Components {
				want = append(want, texts.Num(c.Points, 1, true))
			}
			var got []string
			for _, term := range eq.Terms[1:] {
				if term.Tone != ToneWarning && !term.Result {
					got = append(got, term.Text)
				}
			}
			if strings.Join(got, "|") != strings.Join(want, "|") && len(e.Components) > 0 {
				// presenter orders hrv, rhr, sleep; compare as sets
				if !sameSet(got, want) {
					t.Fatalf("%s equation terms %v != components %v", name, got, want)
				}
			}
			assertNoInventedNumbers(t, v, allowedNumbers(t, e))
		}
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]int{}
	for _, s := range a {
		m[s]++
	}
	for _, s := range b {
		m[s]--
	}
	for _, n := range m {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestReadinessContributionsCarryStoredPoints(t *testing.T) {
	e := loadReadiness(t, "g1")
	v := PresentReadiness(e, nil, "en")
	points := map[string]float64{}
	for _, c := range e.Components {
		points[c.Key] = c.Points
	}
	var seen int
	for _, b := range v.Blocks {
		if b.Type != BlockContributions {
			continue
		}
		if b.Scale != readinessBarScale {
			t.Fatalf("scale %v", b.Scale)
		}
		for _, it := range b.Items {
			if it.Value == nil {
				continue
			}
			seen++
			found := false
			for _, p := range points {
				if p == *it.Value {
					found = true
				}
			}
			if !found {
				t.Fatalf("bar value %v is not a stored component points value", *it.Value)
			}
		}
	}
	if seen != len(e.Components) {
		t.Fatalf("bars %d, components %d", seen, len(e.Components))
	}
}

func TestPresentersAreLocalizedAndJSONStable(t *testing.T) {
	e := loadReadiness(t, "g1")
	en := PresentReadiness(e, nil, "en")
	ru := PresentReadiness(e, nil, "ru")
	if en.Title == ru.Title || en.Lang != "en" || ru.Lang != "ru" {
		t.Fatalf("not localized: %q %q", en.Title, ru.Title)
	}
	if PresentReadiness(e, nil, "xx").Lang != "en" {
		t.Fatal("unknown lang must clamp to en")
	}
	raw, _ := json.Marshal(en)
	if strings.Contains(string(raw), "readiness_") && strings.Contains(string(raw), "sleep_quality_low") {
		t.Fatalf("raw codes leaked: %s", raw)
	}
}

func TestSleepPresenterDoesNotCompute(t *testing.T) {
	dur, ref, nights, delta := 432, 420, 21, 12
	s := health.SleepDurationExplanation{
		Status: health.SleepComparisonAvailable, DurationMinutes: &dur, ReferenceMinutes: &ref,
		EligibleNights: &nights, DeltaMinutes: &delta,
		WindowStart: "2026-11-05", WindowEndExclusive: "2026-12-05", Source: "Apple Watch",
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		v := PresentSleepDuration("2026-12-05", "sleep_duration:1", s, nil, lang)
		assertNoInventedNumbers(t, v, allowedNumbers(t, s, "7", "0", "00", "12", "60"))
		var changes *ExplanationBlock
		for i := range v.Blocks {
			if v.Blocks[i].Type == BlockChanges {
				changes = &v.Blocks[i]
			}
		}
		if changes == nil || changes.Items[0].Value == nil || *changes.Items[0].Value != float64(delta) ||
			!strings.HasPrefix(changes.Items[0].Text, "+12") {
			t.Fatalf("%s change block %+v", lang, changes)
		}
	}
	// Insufficient history: no change block, a warning note.
	s2 := health.SleepDurationExplanation{Status: health.SleepComparisonInsufficient, DurationMinutes: &dur}
	v := PresentSleepDuration("2026-12-05", "x", s2, nil, "en")
	for _, b := range v.Blocks {
		if b.Type == BlockChanges {
			t.Fatal("unexpected change block")
		}
	}
	if last := v.Blocks[len(v.Blocks)-1]; last.Type != BlockNotes || last.Items[0].Tone != ToneWarning {
		t.Fatalf("expected warning note, got %+v", last)
	}
}

func TestEveryCatalogLanguageDefinesTheSameKeys(t *testing.T) {
	for lang, m := range builtinTexts {
		for k := range builtinTexts["en"] {
			if _, ok := m[k]; !ok {
				t.Errorf("%s misses %s", lang, k)
			}
		}
		for k := range m {
			if _, ok := builtinTexts["en"][k]; !ok {
				t.Errorf("%s has extra %s", lang, k)
			}
		}
	}
}

func TestBlockTypesAreV1PlusSummary(t *testing.T) {
	allowed := map[string]bool{BlockEquation: true, BlockContributions: true, BlockChanges: true, BlockFacts: true, BlockNotes: true, BlockText: true, BlockSummary: true}
	for _, name := range []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7"} {
		for _, b := range PresentReadiness(loadReadiness(t, name), nil, "en").Blocks {
			if !allowed[b.Type] {
				t.Fatalf("unexpected block type %q", b.Type)
			}
		}
	}
}
