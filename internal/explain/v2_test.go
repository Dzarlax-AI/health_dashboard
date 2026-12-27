package explain

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"health-receiver/internal/copylint"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

var updateGolden = flag.Bool("update", false, "rewrite the explanation golden files")

var langs = []string{"en", "ru", "sr"}

type v2Case struct {
	name    string
	present func(t *testing.T, lang string) ExplanationView
	// source is the object the numbers shown must come from.
	source func(t *testing.T) any
	// extra are digit runs the presenter derives only by formatting, such as
	// the hours and minutes of a stored number of minutes.
	extra []string
}

func readinessCase(name string, build func(t *testing.T) health.ReadinessExplanation) v2Case {
	return v2Case{
		name:    "readiness_" + name,
		present: func(t *testing.T, lang string) ExplanationView { return PresentReadiness(build(t), nil, lang) },
		source:  func(t *testing.T) any { return build(t) },
	}
}

func sleepCase(name string, s health.SleepDurationExplanation) v2Case {
	return v2Case{
		name: "sleep_duration_" + name,
		present: func(t *testing.T, lang string) ExplanationView {
			return PresentSleepDuration("2026-12-05", "sleep_duration_reference_v1", s, nil, lang)
		},
		source: func(t *testing.T) any { return s },
		extra:  hoursAndMinutes(s.DurationMinutes, s.ReferenceMinutes),
	}
}

func sleepNeedCase(name string, n *insight.ResultSleepNeed) v2Case {
	return v2Case{
		name:    "sleep_need_" + name,
		present: func(t *testing.T, lang string) ExplanationView { return PresentSleepNeed("2026-12-04", n, nil, lang) },
		source:  func(t *testing.T) any { return n },
		// The hours are shown with one decimal, in the language's decimal sign.
		extra: []string{"7.5", "7,5", "8", "8.0", "8,0", "1"},
	}
}

func floatp(v float64) *float64 { return &v }

func window(from, to string) (w struct {
	From string `json:"from"`
	To   string `json:"to"`
}) {
	w.From, w.To = from, to
	return w
}

func hoursAndMinutes(minutes ...*int) []string {
	var out []string
	for _, m := range minutes {
		if m != nil {
			out = append(out, strconv.Itoa(*m/60), fmt.Sprintf("%02d", *m%60), strconv.Itoa(*m%60))
		}
	}
	return out
}

func intp(v int) *int { return &v }

func v2Cases() []v2Case {
	return append([]v2Case{
		// Scored: all three components present, no caps, above the usual score.
		readinessCase("scored", func(t *testing.T) health.ReadinessExplanation {
			e := loadReadiness(t, "g1")
			e.Band, e.Status = "fair", health.ExplanationStatusCalculated
			e.Steps.Caps = nil
			e.Limitations = nil
			e.Components = []health.ExplanationComponent{
				{Key: "hrv", Z: 0.8, Points: 6.4}, {Key: "rhr", Z: 0.5, Points: 2.1}, {Key: "sleep", Z: 0.3, Points: 1.2},
			}
			// The shown score must be the sum the equation shows.
			sum := e.Steps.Intercept
			for _, c := range e.Components {
				sum += c.Points
			}
			e.Displayed = int(math.Round(sum))
			e.Baseline = &health.ExplanationComparison{Displayed: 62}
			e.PreviousDay, e.MoversVsPreviousDay, e.MoversVsBaseline = nil, nil, nil
			e.TopMoversVsPreviousDay, e.TopMoversVsBaseline = nil, nil
			return e
		}),
		// Scored but held down by a ceiling (illness suspicion).
		readinessCase("capped", func(t *testing.T) health.ReadinessExplanation { return loadReadiness(t, "g3") }),
		// Neutral: no component could be calculated.
		readinessCase("neutral", func(t *testing.T) health.ReadinessExplanation { return loadReadiness(t, "g2") }),
		// Missing data: scored from the components that exist.
		readinessCase("missing_data", func(t *testing.T) health.ReadinessExplanation { return loadReadiness(t, "g4") }),
		sleepCase("scored", health.SleepDurationExplanation{
			Status: health.SleepComparisonAvailable, DurationMinutes: intp(375), ReferenceMinutes: intp(420),
			EligibleNights: intp(21), DeltaMinutes: intp(-45),
			WindowStart: "2026-11-05", WindowEndExclusive: "2026-12-05", Source: "Apple Watch",
		}),
		sleepCase("neutral", health.SleepDurationExplanation{
			Status: health.SleepComparisonInsufficient, DurationMinutes: intp(432),
		}),
		sleepCase("missing_data", health.SleepDurationExplanation{Status: health.SleepComparisonNoNight}),
		sleepNeedCase("usual", &insight.ResultSleepNeed{Hours: floatp(7.5), Basis: "usual", N: 14, Window: window("2026-11-20", "2026-12-04")}),
		sleepNeedCase("goal", &insight.ResultSleepNeed{Hours: floatp(8), Basis: "goal", N: 3, Window: window("2026-12-01", "2026-12-04")}),
		sleepNeedCase("none", &insight.ResultSleepNeed{Basis: "none", Window: window("2026-12-01", "2026-12-04")}),
		sleepNeedCase("not_published", nil),
	}, e4Cases()...)
}

func TestExplanationV2Golden(t *testing.T) {
	dir := filepath.Join("testdata", "v2")
	for _, c := range v2Cases() {
		views := map[string]ExplanationView{}
		for _, lang := range langs {
			views[lang] = c.present(t, lang)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(views); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, c.name+".golden.json")
		if *updateGolden {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v (run go test ./internal/explain -update)", c.name, err)
		}
		if !bytes.Equal(want, buf.Bytes()) {
			t.Errorf("%s differs from golden; run go test ./internal/explain -update and review the diff\n%s", c.name, buf.String())
		}
	}
}

func TestExplanationV2Structure(t *testing.T) {
	for _, c := range v2Cases() {
		for _, lang := range langs {
			v := c.present(t, lang)
			if len(v.Blocks) == 0 || v.Blocks[0].Type != BlockSummary {
				t.Fatalf("%s/%s: first block must be summary, got %+v", c.name, lang, v.Blocks)
			}
			sum := v.Blocks[0]
			if sum.Level != LevelSummary || strings.TrimSpace(sum.Text) == "" || sum.Tone == "" {
				t.Errorf("%s/%s: bad summary %+v", c.name, lang, sum)
			}
			if n := len(strings.Fields(sum.Text)); n > 20 {
				t.Errorf("%s/%s: summary text has %d words: %q", c.name, lang, n, sum.Text)
			}
			if n := len(strings.Fields(sum.Action)); n > 15 {
				t.Errorf("%s/%s: summary action has %d words: %q", c.name, lang, n, sum.Action)
			}
			for _, b := range v.Blocks[1:] {
				want := LevelFactors
				switch b.Type {
				case BlockEquation, BlockFacts:
					want = LevelDetails
				case BlockSummary:
					t.Errorf("%s/%s: second summary block", c.name, lang)
				}
				if b.Level != want {
					t.Errorf("%s/%s: block %q has level %d, want %d", c.name, lang, b.Type, b.Level, want)
				}
			}
		}
	}
}

// The readiness number in the summary and in every other place is the stored
// displayed score: the shown score is the explained score.
func TestExplanationV2KeepsNumbersFromSource(t *testing.T) {
	for _, c := range v2Cases() {
		for _, lang := range langs {
			src := c.source(t)
			// "100" is the fixed scale of every score; the energy note also
			// derives what was left from yesterday and what was used since morning.
			extra := append(append([]string{}, c.extra...), "7", "10", "0", "00", "60", "100")
			if e, ok := src.(health.EnergyExplanation); ok && e.Capacity != nil {
				if e.RestoreDelta != nil {
					extra = append(extra, strconv.Itoa(*e.Capacity-*e.RestoreDelta))
				}
			}
			assertNoInventedNumbers(t, c.present(t, lang), allowedNumbers(t, src, extra...))
		}
	}
	for _, name := range []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7"} {
		e := loadReadiness(t, name)
		v := PresentReadiness(e, nil, "en")
		if v.Value.Text == "" || !strings.Contains(v.Title, v.Value.Text) {
			t.Errorf("%s: title %q does not carry the displayed score %q", name, v.Title, v.Value.Text)
		}
		for _, m := range numberRE.FindAllString(v.Blocks[0].Text, -1) {
			if m != v.Value.Text {
				t.Errorf("%s: summary shows %q, displayed score is %q", name, m, v.Value.Text)
			}
		}
	}
}

func levelTexts(v ExplanationView, maxLevel int) []string {
	out := []string{v.Title, v.Value.Text}
	for _, b := range v.Blocks {
		if b.Level > maxLevel {
			continue
		}
		out = append(out, b.Title, b.Text, b.Action)
		for _, term := range b.Terms {
			out = append(out, term.Label, term.Text)
		}
		for _, it := range b.Items {
			out = append(out, it.Label, it.Text, it.Detail)
		}
	}
	return out
}

func TestExplanationV2LevelOneAndTwoPassCopyLint(t *testing.T) {
	var cases []v2Case
	cases = append(cases, v2Cases()...)
	for _, name := range []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7"} {
		cases = append(cases, readinessCase(name, func(t *testing.T) health.ReadinessExplanation { return loadReadiness(t, name) }))
	}
	for _, c := range cases {
		for _, lang := range langs {
			for _, text := range levelTexts(c.present(t, lang), LevelFactors) {
				if text == "" {
					continue
				}
				if problems := copylint.CheckCatalog(lang, text); len(problems) > 0 {
					t.Errorf("%s/%s: %q: %v", c.name, lang, text, problems)
				}
			}
		}
	}
}

func TestExplanationV2TechnicalDetailIsOnLevelThree(t *testing.T) {
	for _, lang := range langs {
		v := PresentReadiness(loadReadiness(t, "g1"), nil, lang)
		var z int
		for _, b := range v.Blocks {
			for _, it := range b.Items {
				if strings.Contains(it.Text+it.Detail, "z = ") || strings.Contains(it.Text, "±") || strings.Contains(it.Text, "n = ") {
					z++
					if b.Level != LevelDetails {
						t.Errorf("%s: technical text %q on level %d", lang, it.Text, b.Level)
					}
				}
			}
		}
		if z == 0 {
			t.Errorf("%s: no technical detail found on level 3", lang)
		}
	}
}

func TestExplanationV2LevelTwoLabelsComeFromCatalog(t *testing.T) {
	for _, lang := range langs {
		v := PresentReadiness(loadReadiness(t, "g1"), nil, lang)
		texts := NewTexts(nil, lang)
		want := map[string]bool{
			texts.Get("presentation.name.heart_rate_variability"): true,
			texts.Get("presentation.name.sleep_total"):            true,
			texts.Get("presentation.name.resting_heart_rate"):     true,
		}
		for _, b := range v.Blocks {
			if b.Type != BlockContributions {
				continue
			}
			for _, it := range b.Items {
				if !want[it.Label] {
					t.Errorf("%s: contribution label %q is not a catalog name", lang, it.Label)
				}
			}
		}
	}
}

// v1Block is what the released app knows: six block types, unknown types and
// fields skipped. It mirrors the Swift decoder's behaviour.
type v1Block struct {
	Type  string `json:"type"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Terms []struct {
		Label string `json:"label"`
		Text  string `json:"text"`
	} `json:"terms"`
	Items []struct {
		Label string `json:"label"`
		Text  string `json:"text"`
	} `json:"items"`
}

func TestExplanationV2StillShowsContentToV1Clients(t *testing.T) {
	v1Types := map[string]bool{"equation": true, "contributions": true, "changes": true, "facts": true, "notes": true, "text": true}
	for _, c := range v2Cases() {
		for _, lang := range langs {
			raw, err := json.Marshal(c.present(t, lang))
			if err != nil {
				t.Fatal(err)
			}
			var old struct {
				Title  string `json:"title"`
				Blocks []v1Block
			}
			if err := json.Unmarshal(raw, &old); err != nil {
				t.Fatal(err)
			}
			var shown []string
			for _, b := range old.Blocks {
				if v1Types[b.Type] {
					shown = append(shown, b.Type)
				}
			}
			if old.Title == "" || len(shown) == 0 {
				t.Errorf("%s/%s: a v1 client would see no content: %s", c.name, lang, raw)
			}
			// The v1 blocks keep their v1 order: the same types, in the same
			// order, as the response without the summary.
			var rest []string
			for _, b := range c.present(t, lang).Blocks[1:] {
				rest = append(rest, b.Type)
			}
			if strings.Join(shown, ",") != strings.Join(rest, ",") {
				t.Errorf("%s/%s: v1 order %v != %v", c.name, lang, shown, rest)
			}
		}
	}
}

func TestReadinessV1BlockOrderIsUnchanged(t *testing.T) {
	order := func(e health.ReadinessExplanation) string {
		var types []string
		blocks := PresentReadiness(e, nil, "en").Blocks
		// The last block is the scale note appended after the v1 blocks.
		if last := blocks[len(blocks)-1]; last.Type != BlockNotes || len(last.Items) != 1 {
			t.Fatalf("last block %+v is not the scale note", last)
		}
		for _, b := range blocks[1 : len(blocks)-1] {
			types = append(types, b.Type)
		}
		return strings.Join(types, ",")
	}
	if got, want := order(loadReadiness(t, "g1")), "equation,contributions,notes,changes,facts"; got != want {
		t.Errorf("g1 order %s, want %s", got, want)
	}
	if got, want := order(loadReadiness(t, "g2")), "equation,text,notes,changes,changes,facts"; got != want {
		t.Errorf("g2 order %s, want %s", got, want)
	}
}

func TestReadinessSummaryCountsActiveHealthCeilingBelowScore(t *testing.T) {
	limit := 65
	e := health.ReadinessExplanation{
		Displayed: 60, Band: "fair", Status: health.ExplanationStatusCalculated,
		Baseline: &health.ExplanationComparison{Displayed: 50},
	}
	// The illness ceiling is active but does not lower a score already below it.
	e.Steps.Caps = []health.ExplanationCap{{Stage: "ceiling", Reason: "illness_suspicion_moderate", Limit: &limit, Before: 60, After: 60}}
	for _, lang := range langs {
		texts := NewTexts(nil, lang)
		b := readinessSummary(texts, e, nil, false)
		if b.Tone != ToneWarning || b.Action != texts.actionText("rest_day") {
			t.Errorf("%s: active ceiling must ask for a lighter day, got tone=%q action=%q text=%q", lang, b.Tone, b.Action, b.Text)
		}
		held := strings.TrimSuffix(strings.Split(texts.Get("summary.readiness_capped"), "{")[0], " ")
		if strings.Contains(b.Text, held) {
			t.Errorf("%s: a ceiling that did not lower the score must not read as holding it down: %q", lang, b.Text)
		}
	}
}

func TestSleepSummaryIneligibleNightShowsDuration(t *testing.T) {
	s := health.SleepDurationExplanation{Status: health.SleepComparisonIneligible, DurationMinutes: intp(312)}
	for _, lang := range langs {
		texts := NewTexts(nil, lang)
		b := sleepSummary(texts, s, func(m int) string { return fmt.Sprintf("%d:%02d", m/60, m%60) })
		if !strings.Contains(b.Text, "5:12") || b.Text == texts.Get("presentation.phrase.no_data") {
			t.Errorf("%s: ineligible night with a duration got %q", lang, b.Text)
		}
	}
}

func TestReadinessSummaryNeutralNamesHealthReasonWithinLimit(t *testing.T) {
	limit := 65
	e := health.ReadinessExplanation{Displayed: 65, Status: health.ExplanationStatusNeutral}
	e.Steps.Caps = []health.ExplanationCap{
		{Stage: "evidence", Reason: "missing_same_day_evidence", Before: 70, After: 65},
		{Stage: "ceiling", Reason: "illness_suspicion_moderate", Limit: &limit, Before: 65, After: 65},
	}
	for _, lang := range langs {
		texts := NewTexts(nil, lang)
		b := readinessSummary(texts, e, e.Steps.Caps[:1], false)
		if n := len(strings.Fields(b.Text)); n > 20 {
			t.Errorf("%s: %d words: %q", lang, n, b.Text)
		}
		if !strings.Contains(b.Text, texts.Get("readiness.cap_illness_suspicion_moderate")) {
			t.Errorf("%s: neutral summary must name the health reason, got %q", lang, b.Text)
		}
		if strings.Contains(b.Text, texts.Get("readiness.cap_missing_same_day_evidence")) {
			t.Errorf("%s: a data reason must not stand in for the health one: %q", lang, b.Text)
		}
	}
}
